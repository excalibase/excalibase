package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

const (
	// mysqlGuardFree is the room on the volume under which the database is held: MySQL aborts on a
	// full binary log disk, so the hold comes with room to spare.
	mysqlGuardFree = int64(1) << 30
	// mysqlGuardTellFree is the room under which staff hear of logs of ours filling a disk.
	mysqlGuardTellFree = 2 * mysqlGuardFree
	mysqlOursMetric    = "database.disk.mysql-logs"
	mysqlOursMessage   = "Project %s: its MySQL disk is nearly full of the platform's own logs, not of data; " +
		"check the upload and every copy"
	// Under mysqlGuardSure one reading is enough: after an outage there may be no time for a second.
	mysqlGuardSure = mysqlGuardFree * 3 / 4
	// A held database takes writes again only clearly under both marks, so it cannot flap.
	mysqlGuardLiftFree = mysqlGuardFree * 3 / 2
	mysqlGuardLiftPart = 0.95
	// mysqlHeldRights are taken from the customer's logins. SELECT, DELETE, DROP (and TRUNCATE) stay.
	mysqlHeldRights = "INSERT, UPDATE, CREATE, CREATE TEMPORARY TABLES, ALTER, INDEX"
)

// mysqlDiskScript prints the volume, the KiB the data files take and the room deleted rows left in
// them. That last reads every table's statistics, so it is asked only once the files are near the
// plan's disk; under that it cannot change what the guard does.
func mysqlDiskScript(plan int64) string {
	near := int64(mysqlGuardLiftPart*float64(plan)) / kibibyte
	return "df -P -k /var/lib/mysql && files=$(" + mysqlFilesSize + ") && echo \"$files\" && " +
		"if [ \"$files\" -ge " + strconv.FormatInt(near, 10) + " ]; then " + mysqlFreeInFiles + "; else echo 0; fi"
}

// mysqlCustomerLogins are the logins whose writes are the customer's.
func mysqlCustomerLogins() []string {
	return []string{provisioner.MySQLUserAdmin, provisioner.MySQLUserApp, provisioner.MySQLUserRuntime}
}

// MySQLDiskGuard holds a MySQL database read-only before its data passes the plan's disk or its
// volume fills (EXC-1260), and lifts the hold when there is room again. Only databases made with
// disk room are watched.
type MySQLDiskGuard struct {
	projects *ProvisioningService
	adapter  *MySQLBackupAdapter
	notices  DiskReadOnlyNotices
	now      func() time.Time
	mu       sync.Mutex
	seen     map[string]*guardSeen
	off      bool
	// alerts and notifier tell staff; both may be nil.
	alerts      *AlertingService
	staffNotify AlertNotifier
}

// SetAlerts wires the staff alert for a disk the platform's logs are filling.
func (g *MySQLDiskGuard) SetAlerts(alerts *AlertingService, notifier AlertNotifier) {
	g.alerts, g.staffNotify = alerts, notifier
}

// SwitchOff leaves the guard one job: lifting the holds it finds. It is set before Start.
func (g *MySQLDiskGuard) SwitchOff() { g.off = true }

// NewMySQLDiskGuard builds the guard; notices may be nil.
func NewMySQLDiskGuard(projects *ProvisioningService, adapter *MySQLBackupAdapter, notices DiskReadOnlyNotices) *MySQLDiskGuard {
	return &MySQLDiskGuard{projects: projects, adapter: adapter, notices: notices, now: time.Now, seen: map[string]*guardSeen{}}
}

// Start looks every DiskGuardInterval while this replica leads, until the returned stop is called.
func (g *MySQLDiskGuard) Start(ctx context.Context, leader LeaderChecker) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		ticker := time.NewTicker(DiskGuardInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if isLeader(ctx, leader) {
					g.sample(ctx)
				}
			}
		}
	}()
	return cancel
}

func (g *MySQLDiskGuard) sample(ctx context.Context) {
	instances, err := g.projects.store.FindAll()
	if err != nil {
		log.Printf("mysql disk guard: list projects: %v", err)
		return
	}
	for _, inst := range instances {
		if !kubeMySQLWithNamespace(inst) || !domain.IsActive(inst.Status) || !g.due(inst.ProjectID) {
			continue
		}
		lookCtx, cancel := context.WithTimeout(ctx, guardReadBudget)
		if err := g.Check(lookCtx, inst); err != nil {
			log.Printf("mysql disk guard: project %s: %v", inst.ProjectID, err)
		}
		cancel()
	}
}

func (g *MySQLDiskGuard) due(projectID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	seen := g.seen[projectID]
	return seen == nil || !g.now().Before(seen.next)
}

// mysqlDiskSpace is one reading: the customer's data against the plan's disk, and the volume's room.
type mysqlDiskSpace struct {
	data, plan, free int64
	// files is what the data files take, deleted room and all.
	files int64
}

// ours says the disk is short of room though the customer's files are within the plan.
func (s mysqlDiskSpace) ours(under int64) bool { return s.files < s.plan && s.free < under }

func (s mysqlDiskSpace) full() bool { return s.data >= s.plan || s.free < mysqlGuardFree }

func (s mysqlDiskSpace) roomy() bool {
	return float64(s.data) < mysqlGuardLiftPart*float64(s.plan) && s.free >= mysqlGuardLiftFree
}

// Check looks at one database once and does what its disk asks for.
func (g *MySQLDiskGuard) Check(ctx context.Context, inst *domain.DatabaseInstance) error {
	cluster, err := g.adapter.kube.GetCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
	if err != nil {
		return fmt.Errorf("read MySQL cluster: %w", err)
	}
	if offline, _, _ := unstructured.NestedBool(cluster.Object, "spec", mocoOfflineField); offline || !k8s.HasDiskRoom(cluster) {
		return nil
	}
	if g.off {
		return g.switchedOff(ctx, inst, cluster)
	}
	space, err := g.space(ctx, inst, cluster)
	if err != nil {
		return fmt.Errorf("read the disk: %w", err)
	}
	state, held := k8s.ReadDiskReadOnly(cluster)
	low, high := g.observe(inst.ProjectID, space, held)
	switch {
	case !held && (low >= guardReadings || space.free < mysqlGuardSure):
		state = k8s.DiskReadOnly{Since: g.now(), Uploads: space.ours(mysqlGuardFree)}
		held, err = g.hold(ctx, inst, state)
	case held && high >= guardReadings && g.now().Sub(state.Since) >= guardHold:
		held, err = g.lift(ctx, inst)
	case held:
		err = g.revoke(ctx, inst, cluster)
	}
	if g.notices != nil {
		g.notices.ReadOnly(ctx, inst, held, held && state.Uploads, false)
	}
	g.tellStaff(ctx, inst, space.ours(mysqlGuardTellFree))
	return err
}

func (g *MySQLDiskGuard) tellStaff(ctx context.Context, inst *domain.DatabaseInstance, breached bool) {
	if g.alerts == nil {
		return
	}
	change := g.alerts.Track("", mysqlOursMetric+"/"+inst.Namespace, breached, func() domain.Alert {
		now := g.now()
		return domain.Alert{
			ID:       fmt.Sprintf(diskAlertIDFormat, mysqlOursMetric, inst.Namespace, now.UnixNano()),
			Severity: alertSeverityCritical, Timestamp: &domain.FlexTime{Time: now},
			Message: fmt.Sprintf(mysqlOursMessage, inst.ProjectID),
		}
	})
	if g.staffNotify != nil && (change.Raised != nil || change.Resolved != nil) {
		g.staffNotify.Notify(ctx, change)
	}
}

func (g *MySQLDiskGuard) switchedOff(ctx context.Context, inst *domain.DatabaseInstance, cluster *unstructured.Unstructured) error {
	_, held := k8s.ReadDiskReadOnly(cluster)
	var err error
	if held {
		held, err = g.lift(ctx, inst)
	}
	if g.notices != nil {
		g.notices.ReadOnly(ctx, inst, held, false, false)
	}
	return err
}

func (g *MySQLDiskGuard) observe(projectID string, space mysqlDiskSpace, held bool) (low, high int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	seen := g.seen[projectID]
	if seen == nil || now.Sub(seen.read) > guardStale {
		seen = &guardSeen{}
		g.seen[projectID] = seen
	}
	seen.low = countWhile(seen.low, !held && space.full())
	seen.high = countWhile(seen.high, held && space.roomy())
	seen.read, seen.next = now, now.Add(DiskGuardInterval)
	far := space.data < space.plan/2 && space.free > 2*mysqlGuardFree
	if held || far {
		seen.next = now.Add(guardIdle)
	}
	return seen.low, seen.high
}

func (g *MySQLDiskGuard) space(ctx context.Context, inst *domain.DatabaseInstance, cluster *unstructured.Unstructured) (mysqlDiskSpace, error) {
	plan, err := k8s.MySQLPlanDisk(cluster)
	if err != nil {
		return mysqlDiskSpace{}, err
	}
	pod := k8s.MySQLPrimaryPod(cluster)
	var out strings.Builder
	if err := g.adapter.streamer.StreamExecInPod(ctx, inst.Namespace, pod, provisioner.MOCOMySQLContainer, []string{"sh", "-c", mysqlDiskScript(plan.Value())}, nil, &out); err != nil {
		return mysqlDiskSpace{}, err
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) < 4 {
		return mysqlDiskSpace{}, unreadableReading(out.String())
	}
	data, err := parseMySQLData(strings.Join(lines[len(lines)-2:], "\n"))
	if err != nil {
		return mysqlDiskSpace{}, err
	}
	volume, err := k8s.ParseDiskFree(strings.Join(lines[:len(lines)-2], "\n"))
	if err != nil {
		return mysqlDiskSpace{}, err
	}
	files, err := strconv.ParseInt(strings.TrimSpace(lines[len(lines)-2]), 10, 64)
	if err != nil {
		return mysqlDiskSpace{}, unreadableReading(out.String())
	}
	return mysqlDiskSpace{data: data, plan: plan.Value(), free: volume.AvailableBytes, files: files * kibibyte}, nil
}

// hold takes the writing rights away, ends the sessions that still have them, and records the hold.
// The note comes first: a platform stopped halfway carries on from it.
func (g *MySQLDiskGuard) hold(ctx context.Context, inst *domain.DatabaseInstance, state k8s.DiskReadOnly) (bool, error) {
	held := false
	err := g.claimed(ctx, inst, func(current *domain.DatabaseInstance, cluster *unstructured.Unstructured) error {
		changed := k8s.WithMySQLDiskReadOnly(cluster, state)
		if err := g.write(ctx, current, changed); err != nil {
			return err
		}
		held = true
		return g.takeRights(ctx, current, changed)
	})
	return held, err
}

// revoke takes the writing rights from the customer's logins, again on every look while held: a
// password reset or a reconcile grants everything afresh. The note is read again under the claim,
// so a hold lifted since the look takes nothing away.
func (g *MySQLDiskGuard) revoke(ctx context.Context, inst *domain.DatabaseInstance, _ *unstructured.Unstructured) error {
	return g.claimed(ctx, inst, func(current *domain.DatabaseInstance, cluster *unstructured.Unstructured) error {
		if _, held := k8s.ReadDiskReadOnly(cluster); !held {
			return nil
		}
		return g.takeRights(ctx, current, cluster)
	})
}

// takeRights is revoke's work; the caller holds the project's claim.
func (g *MySQLDiskGuard) takeRights(ctx context.Context, inst *domain.DatabaseInstance, cluster *unstructured.Unstructured) error {
	pod := k8s.MySQLPrimaryPod(cluster)
	users, err := g.logins(ctx, inst.Namespace, pod)
	if err != nil {
		return err
	}
	// Noted before the rights are taken, so that a stop in between leaves the sessions still to be ended.
	cluster, err = g.unendedIfGivenBack(ctx, inst, cluster, pod, users)
	if err != nil {
		return err
	}
	database := mysqlHeldDatabase(inst)
	var sql strings.Builder
	for _, user := range users {
		fmt.Fprintf(&sql, "REVOKE IF EXISTS %s ON %s.* FROM %s;\n", mysqlHeldRights, database, user.account)
	}
	if _, err := g.adapter.mysqlBatch(ctx, inst.Namespace, pod, sql.String()); err != nil {
		return fmt.Errorf("take the writing rights away: %w", err)
	}
	state, _ := k8s.ReadDiskReadOnly(cluster)
	if state.WritersEnded {
		return nil
	}
	// An open session keeps the rights it began with until it is ended.
	if err := g.endSessions(ctx, inst.Namespace, pod, users); err != nil {
		return err
	}
	state.WritersEnded = true
	return g.write(ctx, inst, k8s.WithMySQLDiskReadOnly(cluster, state))
}

// unendedIfGivenBack notes the sessions as still to be ended when a password reset or a reconcile has
// granted a login writing rights again since they were: one opened since began with them. It returns
// the cluster to go on with.
func (g *MySQLDiskGuard) unendedIfGivenBack(ctx context.Context, inst *domain.DatabaseInstance,
	cluster *unstructured.Unstructured, pod string, users []mysqlLogin) (*unstructured.Unstructured, error) {
	state, _ := k8s.ReadDiskReadOnly(cluster)
	if !state.WritersEnded {
		return cluster, nil
	}
	// The row the REVOKE takes from, named as the grant is.
	database := strings.ReplaceAll(strings.Trim(mysqlHeldDatabase(inst), "`"), "'", "''")
	out, err := g.adapter.mysqlBatch(ctx, inst.Namespace, pod,
		"SELECT COUNT(*) FROM mysql.db WHERE User IN ('"+strings.Join(loginNames(users), "', '")+"') AND Db = '"+database+
			"' AND 'Y' IN (Insert_priv, Update_priv, Create_priv, Create_tmp_table_priv, Alter_priv, Index_priv);\n")
	if err != nil {
		return nil, fmt.Errorf("look for writing rights given back: %w", err)
	}
	if strings.TrimSpace(out) == "0" {
		return cluster, nil
	}
	state.WritersEnded = false
	if err := g.write(ctx, inst, k8s.WithMySQLDiskReadOnly(cluster, state)); err != nil {
		return nil, err
	}
	return g.adapter.kube.GetCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, cluster.GetName())
}

func loginNames(users []mysqlLogin) []string {
	names := make([]string, len(users))
	for i, user := range users {
		names[i] = user.name
	}
	return names
}

type mysqlLogin struct{ name, account string }

// logins are the customer's logins the database holds: a restored copy may lack one.
func (g *MySQLDiskGuard) logins(ctx context.Context, namespace, pod string) ([]mysqlLogin, error) {
	out, err := g.adapter.mysqlBatch(ctx, namespace, pod,
		"SELECT User FROM mysql.user WHERE User IN ('"+strings.Join(mysqlCustomerLogins(), "', '")+"');\n")
	if err != nil {
		return nil, fmt.Errorf("list the logins: %w", err)
	}
	found := map[string]bool{}
	for _, line := range strings.Fields(out) {
		found[line] = true
	}
	var users []mysqlLogin
	for _, name := range mysqlCustomerLogins() {
		if found[name] {
			users = append(users, mysqlLogin{name: name, account: provisioner.MySQLAccount(name)})
		}
	}
	if len(users) == 0 {
		return nil, errors.New("the database holds none of the customer's logins")
	}
	return users, nil
}

// mysqlEndSessionTries bounds one look's tries at ending the sessions; the next look tries again.
const mysqlEndSessionTries = 5

// mysqlEndSessionPause is given a killed session to roll back and leave before the next list.
const mysqlEndSessionPause = 300 * time.Millisecond

// endSessions ends every session the customer's logins had when first listed, which is after the
// rights were taken away. One opened later cannot write, so a client that reconnects is left alone.
func (g *MySQLDiskGuard) endSessions(ctx context.Context, namespace, pod string, users []mysqlLogin) error {
	left, err := g.sessions(ctx, namespace, pod, users)
	if err != nil {
		return err
	}
	for try := 0; len(left) > 0; try++ {
		if try == mysqlEndSessionTries {
			return fmt.Errorf("%d sessions are still open after %d tries to end them", len(left), try)
		}
		// One that ended between the list and its KILL stops the batch: the next list settles it.
		_, err := g.adapter.mysqlBatch(ctx, namespace, pod, provisioner.MySQLKillSessionsSQL(left))
		if err != nil && !strings.Contains(err.Error(), "Unknown thread") {
			return fmt.Errorf("end the open sessions: %w", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(mysqlEndSessionPause):
		}
		open, err := g.sessions(ctx, namespace, pod, users)
		if err != nil {
			return err
		}
		left = slices.DeleteFunc(left, func(id int64) bool { return !slices.Contains(open, id) })
	}
	return nil
}

func (g *MySQLDiskGuard) sessions(ctx context.Context, namespace, pod string, users []mysqlLogin) ([]int64, error) {
	out, err := g.adapter.mysqlBatch(ctx, namespace, pod,
		"SELECT ID FROM information_schema.processlist WHERE USER IN ('"+strings.Join(loginNames(users), "', '")+"');\n")
	if err != nil {
		return nil, fmt.Errorf("list the open sessions: %w", err)
	}
	var ids []int64
	for _, field := range strings.Fields(out) {
		id, err := strconv.ParseInt(field, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("unexpected session id %q", field)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// lift gives the rights back and then drops the note, so a platform stopped halfway lifts again.
func (g *MySQLDiskGuard) lift(ctx context.Context, inst *domain.DatabaseInstance) (bool, error) {
	held := true
	err := g.claimed(ctx, inst, func(current *domain.DatabaseInstance, cluster *unstructured.Unstructured) error {
		if err := g.giveRights(ctx, current, cluster); err != nil {
			return err
		}
		if err := g.write(ctx, current, k8s.WithoutMySQLDiskReadOnly(cluster)); err != nil {
			return err
		}
		held = false
		return nil
	})
	return held, err
}

// giveRights grants the customer's logins everything again; the caller holds the project's claim.
func (g *MySQLDiskGuard) giveRights(ctx context.Context, inst *domain.DatabaseInstance, cluster *unstructured.Unstructured) error {
	pod := k8s.MySQLPrimaryPod(cluster)
	users, err := g.logins(ctx, inst.Namespace, pod)
	if err != nil {
		return err
	}
	database := mysqlHeldDatabase(inst)
	var sql strings.Builder
	for _, user := range users {
		fmt.Fprintf(&sql, "GRANT ALL PRIVILEGES ON %s.* TO %s;\n", database, user.account)
	}
	if _, err := g.adapter.mysqlBatch(ctx, inst.Namespace, pod, sql.String()); err != nil {
		return fmt.Errorf("give the writing rights back: %w", err)
	}
	return nil
}

func mysqlHeldDatabase(inst *domain.DatabaseInstance) string {
	name := inst.DatabaseName
	if name == "" {
		name = defaultRestoreDatabase
	}
	return provisioner.MySQLGrantIdent(name)
}

// claimed runs act under the project's claim, on the project and cluster as they are then. While
// another operation holds the project nothing is done; the next look comes back.
func (g *MySQLDiskGuard) claimed(ctx context.Context, inst *domain.DatabaseInstance,
	act func(*domain.DatabaseInstance, *unstructured.Unstructured) error) error {
	current, release, err := g.projects.holdProject(ctx, inst.ProjectID, OperationDiskGuard, requireActive)
	if errors.Is(err, ErrProjectOperationRunning) {
		return nil
	}
	if err != nil {
		return err
	}
	defer release()
	cluster, err := g.adapter.kube.GetCRD(ctx, k8s.MOCOClusterGVR, current.Namespace, k8s.MySQLClusterName(current.Infra))
	if err != nil {
		return err
	}
	return act(current, cluster)
}

func (g *MySQLDiskGuard) write(ctx context.Context, inst *domain.DatabaseInstance, cluster *unstructured.Unstructured) error {
	if err := g.adapter.kube.UpdateCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, cluster); err != nil {
		return fmt.Errorf(writeClusterFailed, err)
	}
	return nil
}
