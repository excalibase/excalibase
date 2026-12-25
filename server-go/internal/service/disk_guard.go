package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// OperationDiskGuard is the claim the disk guard changes a cluster under.
const OperationDiskGuard ProjectOperation = "disk space guard"

const (
	guardGiB = int64(1) << 30
	// guardReserve is the free room at which a database is held read-only: the volume is about to run out.
	// On a Free disk it is about 90 % on the meter, after the 80 % warning. It covers what a fast writer
	// takes between two looks (about 28 MB/s measured, 5 s a look) until the hold reaches its sessions.
	// The WAL stops growing at its ceiling and the usage is flat once writes stop (measured).
	guardReserve = guardGiB / 2
	// A small disk keeps no more than a quarter free.
	guardMarkQuarter = 4
	// One reading is enough under this share of the reserve.
	guardSureNumerator, guardSureDenominator = 3, 4
	// guardWALAllowance is the WAL a database is counted to have even when an idle one holds less: the
	// next writes take that room first.
	guardWALAllowance = guardGiB / 2
	// guardHold is the least time a database stays read-only, so it cannot flap.
	guardHold = 10 * time.Minute
	// DiskGuardInterval is how often the guard looks; a disk far from the mark is read every guardIdle.
	DiskGuardInterval = 5 * time.Second
	guardIdle         = 30 * time.Second
	guardFar          = 4
	// guardStale is the age from which an earlier reading no longer counts towards two in a row.
	guardStale = 2 * time.Minute
	// guardReadBudget bounds one read; a server that is gone does not answer.
	guardReadBudget = 8 * time.Second
	guardReadings   = 2
	guardParallel   = 16
	guardTimeout    = 30 * time.Second

	staffDiskMetric = "database.disk.uploads"
)

// diskReadCommand prints the database volume's use, the number of WAL files waiting for upload and the
// KiB the WAL takes.
var diskReadCommand = []string{"sh", "-c",
	`df -P -k "$PGDATA" && { ls "$PGDATA/pg_wal/archive_status" 2>/dev/null | grep -c '\.ready$' || true; } && du -sk "$PGDATA/pg_wal" 2>/dev/null | cut -f1`}

const badReadingFormat = "%w: %q"

// diskReadLines is df's header and volume, then the two figures.
const (
	diskReadLines = 4
	kibibyte      = int64(1) << 10
)

var errDiskReading = errors.New("unreadable disk reading")

// diskSpace is one reading: available is the free room less what the WAL has still to take.
type diskSpace struct {
	size, available, waiting int64
	// platformLow is a volume with room that the platform's own files are filling.
	platformLow bool
	// data is what the database's files take and volumeRoom what the volume has above the safety room.
	data, volumeRoom int64
	// roomCaused is data within the plan or its line, so that only the volume can hold this database.
	roomCaused bool
	// platform is a volume with room that our own files have filled while the data is within the plan.
	platform bool
}

func readOnlyMark(size int64) int64 {
	return min(guardReserve, size/guardMarkQuarter)
}

// leaveMark is the free room at which a read-only database takes writes again: half as much again as
// the mark it went under, so a figure hovering at the mark does not switch it back and forth.
func leaveMark(mark int64) int64 { return mark + mark/2 }

// DiskReadOnlyNotices tells a project's owners that their database is read-only, and that it no longer is.
type DiskReadOnlyNotices interface {
	ReadOnly(ctx context.Context, inst *domain.DatabaseInstance, held, uploads, rescued bool)
}

// DiskGuard holds a database read-only before its disk is full (EXC-1046). A full disk stops Postgres,
// CloudNativePG will not start it again, and the customer can then neither read nor delete. It acts on
// two readings in a row (one is enough under half the mark), and a reading it could not take changes
// nothing in either direction.
type DiskGuard struct {
	off      bool
	projects *ProvisioningService
	alerts   *AlertingService
	notices  DiskReadOnlyNotices
	notifier AlertNotifier
	now      func() time.Time
	mu       sync.Mutex
	seen     map[string]*guardSeen
	// looking names the databases being looked at, slots bounds how many at once.
	looking map[string]bool
	// missingSince is when a gigabyte asked for was first seen not to be on the volume.
	missingSince map[string]time.Time
	slots        chan struct{}
	passes       sync.WaitGroup
	// probes are the looks into the files of held databases.
	probes map[string]probeState
}

// guardSeen is what the earlier readings of one database said.
type guardSeen struct {
	low, high  int
	read, next time.Time
	// logins is when the platform's logins were last set writable during a hold.
	logins time.Time
}

// NewDiskGuard builds the guard. notices, alerts and the notifier may be nil.
func NewDiskGuard(projects *ProvisioningService, alerts *AlertingService, notices DiskReadOnlyNotices) *DiskGuard {
	return &DiskGuard{projects: projects, alerts: alerts, notices: notices, now: time.Now, seen: map[string]*guardSeen{},
		looking: map[string]bool{}, probes: map[string]probeState{}, missingSince: map[string]time.Time{}, slots: make(chan struct{}, guardParallel)}
}

// SetNotifier mails the platform's admins when a disk filled with backups that could not be uploaded.
func (g *DiskGuard) SetNotifier(notifier AlertNotifier) { g.notifier = notifier }

// SwitchOff leaves the guard one job: lifting the holds it finds. It is set before Start.
func (g *DiskGuard) SwitchOff() { g.off = true }

// SwitchedOff says whether the operator switched the guard off.
func (g *DiskGuard) SwitchedOff() bool { return g.off }

// Guards says which databases are watched: running Postgres databases on Kubernetes. A paused or
// sleeping database takes no writes, a replica is read-only already.
func (g *DiskGuard) Guards(inst *domain.DatabaseInstance) bool {
	return hasCluster(inst) && inst.Status == string(domain.StatusActive) && inst.DeploymentMode != domain.ModeDocker &&
		!inst.IsReadReplica()
}

// Sample looks at every database that is due.
func (g *DiskGuard) Sample(ctx context.Context) {
	instances, err := g.projects.store.FindAll()
	if err != nil {
		log.Printf("disk guard: list projects: %v", err)
		return
	}
	// The pass does not wait: a database on a lost server must not slow the look at the others.
	for _, inst := range instances {
		if !g.Guards(inst) || !g.begin(inst.ProjectID) {
			continue
		}
		g.passes.Add(1)
		go func() {
			defer g.passes.Done()
			defer g.end(inst.ProjectID)
			g.slots <- struct{}{}
			defer func() { <-g.slots }()
			g.checkSafely(ctx, inst)
		}()
	}
}

// begin claims a due database for one look at a time.
func (g *DiskGuard) begin(projectID string) bool {
	if !g.due(projectID) {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.looking[projectID] {
		return false
	}
	g.looking[projectID] = true
	return true
}

func (g *DiskGuard) end(projectID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.looking, projectID)
}

// readContext bounds one read of one database: a server that is gone does not answer.
func readContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, guardReadBudget)
}

func (g *DiskGuard) checkSafely(ctx context.Context, inst *domain.DatabaseInstance) {
	defer func() {
		if recovered := recover(); recovered != nil {
			log.Printf("ERROR: disk guard: project %s panicked: %v", inst.ProjectID, recovered)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, guardTimeout)
	defer cancel()
	if err := g.Check(ctx, inst); err != nil {
		log.Printf("disk guard: project %s: %v", inst.ProjectID, err)
	}
}

func (g *DiskGuard) due(projectID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	seen := g.seen[projectID]
	return seen == nil || !g.now().Before(seen.next)
}

// release ends a hold found on a database that is not on the Free plan, at once and without reading its
// disk, and closes its warning when there is none.
func (g *DiskGuard) release(ctx context.Context, inst *domain.DatabaseInstance, held bool) error {
	var err error
	if held {
		var lifted bool
		lifted, err = g.lift(ctx, inst)
		if !lifted {
			// Still held: looked at again soon, and nothing is said of a hold that is on its way out.
			return err
		}
	}
	g.lookLater(inst.ProjectID)
	g.tell(ctx, inst, false, false, false)
	return err
}

// closeStaffAlerts closes what the guard told staff about a database it no longer watches.
func (g *DiskGuard) closeStaffAlerts(ctx context.Context, inst *domain.DatabaseInstance) {
	for _, metric := range []string{staffDownMetric, staffNoRescueMetric, staffNotGrownMetric, staffLogsMetric} {
		g.staffAlert(ctx, metric, inst, false, "")
	}
}

// keepLoginsWritable sets the platform's logins writable again from time to time while a database is
// held: the hold is on the cluster and the exemption in its data, and one must not be there without the other.
func (g *DiskGuard) keepLoginsWritable(ctx context.Context, inst *domain.DatabaseInstance, cluster *unstructured.Unstructured) error {
	g.mu.Lock()
	seen := g.seen[inst.ProjectID]
	due := seen != nil && g.now().Sub(seen.logins) >= guardIdle
	if due {
		seen.logins = g.now()
	}
	g.mu.Unlock()
	if !due {
		return nil
	}
	_, err := g.projects.podPsql(ctx, inst.Namespace, primaryOf(inst, cluster), superuserPsqlCommand(defaultPostgresSuperuser, 0),
		superuserScript(keepPlatformWritableSQL()))
	return err
}

// lookLater leaves a database alone for the idle interval.
func (g *DiskGuard) lookLater(projectID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.seen[projectID] = &guardSeen{next: g.now().Add(guardIdle)}
}

// missingFor is how long a gigabyte asked for has been seen not to have arrived. It outlives the
// readings, which are dropped when they grow old.
func (g *DiskGuard) missingFor(projectID string, missing bool) time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !missing {
		delete(g.missingSince, projectID)
		return 0
	}
	since, seen := g.missingSince[projectID]
	if !seen {
		since = g.now()
		g.missingSince[projectID] = since
	}
	return g.now().Sub(since)
}

// missed notes a reading that could not be taken.
func (g *DiskGuard) missed(projectID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if seen := g.seen[projectID]; seen != nil {
		seen.high = 0
	}
}

func (g *DiskGuard) forget(projectID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.seen, projectID)
}

// Check looks at one database once and does what its disk asks for.
func (g *DiskGuard) Check(ctx context.Context, inst *domain.DatabaseInstance) error {
	cluster, err := g.projects.projectCluster(ctx, inst)
	if err != nil {
		g.forget(inst.ProjectID)
		return err
	}
	state, held := k8s.ReadDiskReadOnly(cluster)
	// A database whose volume has room is held at its plan's disk on every plan (owner, 24 Dec 2026).
	// Of the others only a Free one is held. A paid one is looked at for a hold it got as a Free one,
	// which has to end: the customer is told that a bigger plan is a way out.
	planDisk, hasRoom := planDiskOfRoom(cluster)
	if g.off {
		g.closeStaffAlerts(ctx, inst)
		return g.release(ctx, inst, held)
	}
	if !hasRoom && inst.Tier != domain.Free {
		return g.release(ctx, inst, held)
	}
	if k8s.ClusterDiskFull(cluster) {
		g.forget(inst.ProjectID)
		return g.down(ctx, inst, cluster)
	}
	space, err := g.space(ctx, inst, cluster)
	if err != nil {
		// What was read before still counts towards a hold. Lifting one starts again: two readings with room
		// in a row, nothing unread between them.
		g.missed(inst.ProjectID)
		return fmt.Errorf("read the disk: %w", err)
	}
	g.staffAlert(ctx, staffDownMetric, inst, false, "")
	g.staffAlert(ctx, staffLogsMetric, inst, space.platformLow,
		"Project %s: the platform's own files (logs) are filling its database disk though its data is under the plan's size. "+
			"It turns read-only with 1 GiB left")
	// The room replaces the extra gigabyte.
	var rescue rescueState
	if planDisk == 0 {
		if rescue, err = g.rescueOf(ctx, inst, cluster, space.size); err != nil {
			return err
		}
	}
	if rescue.grown {
		space = space.withoutRescue()
	}
	low, high := g.observe(inst.ProjectID, space, held)
	mark := readOnlyMark(space.size)
	if held && planDisk == 0 {
		if state, err = g.reclassify(ctx, inst, cluster, space, state); err != nil {
			return err
		}
	}
	switch {
	case !held && space.available < mark && (low >= guardReadings || space.available < mark*guardSureNumerator/guardSureDenominator):
		// A volume with room that is running out under the plan's size is filled by our own files, whatever
		// the uploads say; only an older disk asks the archiver.
		uploads := planDisk > 0 && space.platform
		if planDisk == 0 {
			uploads, _ = g.uploadsFailing(ctx, inst, cluster, space.waiting, mark)
		}
		state = k8s.DiskReadOnly{Since: g.now(), Uploads: uploads, Room: space.roomCaused}
		held, err = g.hold(ctx, inst, state)
	case held && !state.WritersEnded:
		err = g.endWriters(ctx, inst, state)
	case held && high >= guardReadings && g.now().Sub(state.Since) >= guardHold:
		var lifted bool
		lifted, err = g.lift(ctx, inst)
		held = !lifted
	case held && planDisk > 0 && space.data > space.size-liftMargin(space.size) && g.now().Sub(state.Since) >= guardHold:
		var lifted bool
		lifted, err = g.liftByRoomInside(ctx, inst, cluster, space)
		held = !lifted
	case !held && planDisk > 0:
		err = errors.Join(g.dropLine(ctx, inst, cluster, space), g.capTempFiles(ctx, inst, cluster))
	default:
		err = g.capTempFiles(ctx, inst, cluster)
	}
	return errors.Join(err, g.afterLook(ctx, inst, cluster, rescue, state, held))
}

// observe counts the readings in a row on either side of the marks and sets when to look next.
func (g *DiskGuard) observe(projectID string, space diskSpace, held bool) (low, high int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	seen := g.seen[projectID]
	if seen == nil || now.Sub(seen.read) > guardStale {
		seen = &guardSeen{}
		g.seen[projectID] = seen
	}
	mark := readOnlyMark(space.size)
	seen.low = countWhile(seen.low, !held && space.available < mark)
	seen.high = countWhile(seen.high, held && space.available >= leaveMark(mark))
	seen.read, seen.next = now, now.Add(DiskGuardInterval)
	if !held && space.available > guardFar*mark {
		seen.next = now.Add(guardIdle)
	}
	return seen.low, seen.high
}

func countWhile(count int, holds bool) int {
	if holds {
		return count + 1
	}
	return 0
}

func primaryOf(inst *domain.DatabaseInstance, cluster *unstructured.Unstructured) string {
	if primary, _, _ := unstructured.NestedString(cluster.Object, cnpgStatusField, currentPrimaryField); primary != "" {
		return primary
	}
	return inst.Infra.PostgresPrimaryPod()
}

func (g *DiskGuard) space(ctx context.Context, inst *domain.DatabaseInstance, cluster *unstructured.Unstructured) (diskSpace, error) {
	ctx, cancel := readContext(ctx)
	defer cancel()
	planDisk, hasRoom := planDiskOfRoom(cluster)
	command := diskReadCommand
	if hasRoom {
		command = roomReadCommand
	}
	output, err := g.projects.k8sClient.ExecInPod(ctx, inst.Namespace, primaryOf(inst, cluster), postgresContainer, command)
	if err != nil {
		return diskSpace{}, err
	}
	if !hasRoom {
		return parseDiskSpace(output)
	}
	reading, err := parseRoomReading(output)
	if err != nil {
		return diskSpace{}, err
	}
	state, held := k8s.ReadDiskReadOnly(cluster)
	return reading.space(planDisk, k8s.ReadDiskLine(cluster).Files, held && (state.Uploads || state.Room)), nil
}

func unreadableReading(output string) error {
	return fmt.Errorf(badReadingFormat, errDiskReading, output)
}

func parseDiskSpace(output string) (diskSpace, error) {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	if len(lines) < diskReadLines {
		return diskSpace{}, unreadableReading(output)
	}
	cut := len(lines) - 2
	waiting, waitingErr := strconv.ParseInt(strings.TrimSpace(lines[cut]), 10, 64)
	walKiB, walErr := strconv.ParseInt(strings.TrimSpace(lines[cut+1]), 10, 64)
	if waitingErr != nil || walErr != nil {
		return diskSpace{}, unreadableReading(output)
	}
	usage, err := k8s.ParseDiskFree(strings.Join(lines[:cut], "\n"))
	if err != nil {
		return diskSpace{}, err
	}
	stillWAL := max(0, min(guardWALAllowance, usage.SizeBytes/guardMarkQuarter)-walKiB*kibibyte)
	return diskSpace{size: usage.SizeBytes, available: max(0, usage.AvailableBytes-stillWAL), waiting: waiting * walSegmentBytes}, nil
}

// afterLook does what a hold, or the lack of one, calls for once the disk was read: the extra gigabyte,
// the platform's logins and the owners' warning.
func (g *DiskGuard) afterLook(ctx context.Context, inst *domain.DatabaseInstance, cluster *unstructured.Unstructured,
	rescue rescueState, state k8s.DiskReadOnly, held bool) error {
	var err error
	given := rescue.given
	// A disk our own failed uploads filled does not cost the customer their one gigabyte.
	if held && rescue.due && !state.Uploads {
		granted := g.grant(ctx, inst)
		err, given = granted, granted == nil
	}
	if held {
		err = errors.Join(err, g.keepLoginsWritable(ctx, inst, cluster), g.regrow(ctx, inst, cluster, rescue))
	}
	// The owners are told of the gigabyte once the volume has it. While it is on its way they hear nothing
	// yet; a volume that does not grow is the platform's to fix, and the warning then promises nothing.
	missing := held && given && !rescue.grown
	if g.missingFor(inst.ProjectID, missing) < guardGrowGrace && missing {
		return err
	}
	g.staffAlert(ctx, staffNotGrownMetric, inst, missing,
		"Project %s: its database is read-only and the storage has not given it the extra gigabyte it was asked for")
	g.tell(ctx, inst, held, state.Uploads, held && rescue.grown)
	return err
}

// change rewrites the database's cluster under the project's claim, so no other operation or platform
// replica writes it meanwhile. done is false when another operation holds the project; the next look retries.
func (g *DiskGuard) change(ctx context.Context, inst *domain.DatabaseInstance,
	rewrite func(*domain.DatabaseInstance, *unstructured.Unstructured) (*unstructured.Unstructured, error)) (done bool, err error) {
	current, release, err := g.projects.holdProject(ctx, inst.ProjectID, OperationDiskGuard, requireActive)
	if errors.Is(err, ErrProjectOperationRunning) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer release()
	cluster, err := g.projects.projectCluster(ctx, current)
	if err != nil {
		return false, err
	}
	changed, err := rewrite(current, cluster)
	if err != nil {
		return false, err
	}
	if err := g.projects.k8sClient.UpdateCRD(ctx, k8s.CNPGClusterGVR, current.Namespace, changed); err != nil {
		return false, fmt.Errorf("write the cluster: %w", err)
	}
	return true, nil
}

func (g *DiskGuard) hold(ctx context.Context, inst *domain.DatabaseInstance, state k8s.DiskReadOnly) (bool, error) {
	return g.change(ctx, inst, func(current *domain.DatabaseInstance, cluster *unstructured.Unstructured) (*unstructured.Unstructured, error) {
		// First, while the database still takes writes: the platform's own logins stay writable.
		_, err := g.projects.podPsql(ctx, current.Namespace, primaryOf(current, cluster),
			superuserPsqlCommand(defaultPostgresSuperuser, 0), superuserScript(keepPlatformWritableSQL(), reconnectPlatformSQL()))
		if err != nil {
			return nil, fmt.Errorf("keep the platform's logins writable: %w", err)
		}
		return k8s.WithDiskReadOnly(cluster, state), nil
	})
}

// endWriters runs one look after the hold, when the setting has been reloaded.
func (g *DiskGuard) endWriters(ctx context.Context, inst *domain.DatabaseInstance, state k8s.DiskReadOnly) error {
	_, err := g.change(ctx, inst, func(current *domain.DatabaseInstance, cluster *unstructured.Unstructured) (*unstructured.Unstructured, error) {
		_, err := g.projects.podPsql(ctx, current.Namespace, primaryOf(current, cluster),
			superuserPsqlCommand(defaultPostgresSuperuser, 0), endWritersSQL())
		if err != nil {
			return nil, fmt.Errorf("end the transactions still writing: %w", err)
		}
		state.WritersEnded = true
		return k8s.WithDiskReadOnly(cluster, state), nil
	})
	return err
}

func (g *DiskGuard) lift(ctx context.Context, inst *domain.DatabaseInstance) (bool, error) {
	return g.change(ctx, inst, func(_ *domain.DatabaseInstance, cluster *unstructured.Unstructured) (*unstructured.Unstructured, error) {
		return k8s.WithoutDiskReadOnly(cluster), nil
	})
}

// capTempFiles gives a database made before the cap its plan's temp_file_limit.
func (g *DiskGuard) capTempFiles(ctx context.Context, inst *domain.DatabaseInstance, cluster *unstructured.Unstructured) error {
	plan, err := g.projects.tierConfig(ctx, inst.Tier)
	if err != nil {
		return err
	}
	if _, differs := k8s.WithTempFileLimit(cluster, plan.TempFileLimit); !differs {
		return nil
	}
	_, err = g.change(ctx, inst, func(_ *domain.DatabaseInstance, fresh *unstructured.Unstructured) (*unstructured.Unstructured, error) {
		changed, _ := k8s.WithTempFileLimit(fresh, plan.TempFileLimit)
		return changed, nil
	})
	return err
}

// tell keeps the owners' warning, and the admins' alert for a disk our own uploads filled, in step
// with the hold.
func (g *DiskGuard) tell(ctx context.Context, inst *domain.DatabaseInstance, held, uploads, rescued bool) {
	if g.notices != nil {
		g.notices.ReadOnly(ctx, g.current(ctx, inst), held, uploads, rescued)
	}
	g.staffAlert(ctx, staffDiskMetric, inst, held && uploads,
		"Project %s: its database disk filled with our own files (logs waiting for upload or kept for a reader), and it is now read-only. Fix that; it takes writes again by itself")
}

// current is the project's record now, which may have been given its extra gigabyte during this look.
func (g *DiskGuard) current(ctx context.Context, inst *domain.DatabaseInstance) *domain.DatabaseInstance {
	if fresh, err := g.projects.store.FindByProjectID(inst.ProjectID); err == nil && fresh != nil {
		return fresh
	}
	return inst
}

// staffAlert keeps one platform alert per namespace open while breached, and mails the admins of changes.
// message takes the project id.
func (g *DiskGuard) staffAlert(ctx context.Context, metric string, inst *domain.DatabaseInstance, breached bool, message string) {
	if g.alerts == nil {
		return
	}
	change := g.alerts.Track("", metric+"/"+inst.Namespace, breached, func() domain.Alert {
		now := g.now()
		return domain.Alert{
			ID:       fmt.Sprintf(diskAlertIDFormat, metric, inst.Namespace, now.UnixNano()),
			Severity: alertSeverityCritical, Timestamp: &domain.FlexTime{Time: now},
			Message: fmt.Sprintf(message, inst.ProjectID),
		}
	})
	if g.notifier != nil && (change.Raised != nil || change.Resolved != nil) {
		g.notifier.Notify(ctx, change)
	}
}

// Start looks every DiskGuardInterval while this replica leads, until the returned stop is called.
func (g *DiskGuard) Start(ctx context.Context, leader LeaderChecker) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		ticker := time.NewTicker(DiskGuardInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				g.sampleIfLeader(ctx, leader)
			}
		}
	}()
	return cancel
}

func (g *DiskGuard) sampleIfLeader(ctx context.Context, leader LeaderChecker) {
	leading, err := leader.IsLeader(ctx)
	if err != nil {
		log.Printf("disk guard: leadership check: %v", err)
		return
	}
	if leading {
		g.Sample(ctx)
	}
}
