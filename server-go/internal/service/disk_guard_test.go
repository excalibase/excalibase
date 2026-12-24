package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// guardDisk is the disk the guard reads, in KiB: the Free plan's 5Gi volume with 4.57 GiB usable.
type guardDisk struct {
	availableKiB, waiting int64
	// walKiB is what the WAL takes; zero is its full size, so nothing is held back for it.
	walKiB  int64
	readErr error
	garbled bool
	// sizeKiB is the volume's size as df reads it; zero is a Free database's own disk.
	sizeKiB int64
	// archiver is what pg_stat_archiver reads: seconds since the last upload, failures, whether the
	// latest was a failure. Empty is no answer.
	archiver string
	// dataKiB is the database's own files, printed when the reading asks for them.
	dataKiB int64
	// reusableKiB is the free room inside the files, probes how often it was asked for.
	reusableKiB int64
	probeErr    error
	probes      int
}

const guardDiskSizeKiB = 4_900_000

// kib turns GiB into KiB.
func kib(gib float64) int64 { return int64(gib * 1024 * 1024) }

func (d *guardDisk) answer(cmd []string) (string, error) {
	if strings.Contains(strings.Join(cmd, " "), "pg_stat_archiver") {
		if d.archiver == "" {
			return "", errors.New("psql: no connection")
		}
		return d.archiver + "\n", nil
	}
	if cmd[0] == "psql" && slices.Contains(cmd, "-tA") {
		d.probes++
		return fmt.Sprintf("reusable=%d\n", d.reusableKiB*1024), d.probeErr
	}
	if cmd[0] != "sh" {
		return "", nil
	}
	if d.readErr != nil {
		return "", d.readErr
	}
	if d.garbled {
		return "df: nothing", nil
	}
	wal := d.walKiB
	if wal == 0 {
		wal = kib(1)
	}
	reading := fmt.Sprintf("Filesystem 1024-blocks Used Available Capacity Mounted\n/dev/x %d %d %d 50%% /var/lib/postgresql/data\n%d\n%d\n",
		d.size(), d.size()-d.availableKiB, d.availableKiB, d.waiting, wal)
	if strings.Contains(cmd[len(cmd)-1], "$PGDATA/base") {
		reading += fmt.Sprintf("%d\n", d.dataKiB)
	}
	return reading, nil
}

func (d *guardDisk) size() int64 {
	if d.sizeKiB != 0 {
		return d.sizeKiB
	}
	return guardDiskSizeKiB
}

type heldNotice struct{ held, uploads, rescued bool }

type recordedReadOnly struct{ told []heldNotice }

func (r *recordedReadOnly) ReadOnly(_ context.Context, _ *domain.DatabaseInstance, held, uploads, rescued bool) {
	r.told = append(r.told, heldNotice{held, uploads, rescued})
}

func (r *recordedReadOnly) last() heldNotice {
	if len(r.told) == 0 {
		return heldNotice{}
	}
	return r.told[len(r.told)-1]
}

type guardLab struct {
	t       *testing.T
	guard   *DiskGuard
	svc     *ProvisioningService
	mock    *k8s.MockClient
	disk    *guardDisk
	notices *recordedReadOnly
	alerts  *AlertingService
	clock   time.Time
}

func newGuardLab(t *testing.T) *guardLab {
	t.Helper()
	svc, _, mock := setupClusterChangeTest(t)
	lab := &guardLab{t: t, svc: svc, mock: mock, disk: &guardDisk{availableKiB: kib(3)}, notices: &recordedReadOnly{},
		alerts: NewAlertingService(t.TempDir()), clock: time.Date(2026, 12, 24, 3, 0, 0, 0, time.UTC)}
	mock.ExecAnswer = lab.disk.answer
	lab.guard = NewDiskGuard(svc, lab.alerts, lab.notices)
	lab.guard.now = func() time.Time { return lab.clock }
	return lab
}

// look is one tick later.
func (l *guardLab) look() error {
	l.t.Helper()
	l.clock = l.clock.Add(DiskGuardInterval)
	inst, err := l.svc.store.FindByProjectID(testOpsDB)
	if err != nil {
		l.t.Fatal(err)
	}
	defer l.guard.passes.Wait() // the look into the files runs beside
	return l.guard.Check(context.Background(), inst)
}

func (l *guardLab) looks(n int) {
	l.t.Helper()
	for range n {
		if err := l.look(); err != nil {
			l.t.Fatalf("check: %v", err)
		}
	}
}

func (l *guardLab) held() (k8s.DiskReadOnly, bool) {
	return k8s.ReadDiskReadOnly(opsCluster(l.t, l.mock))
}

func (l *guardLab) wantHeld(want bool) {
	l.t.Helper()
	_, held := l.held()
	parameter := clusterField(l.t, opsCluster(l.t, l.mock), "postgresql", "parameters", "default_transaction_read_only")
	if held != want || (parameter == "on") != want {
		l.t.Fatalf("held %v, parameter %q, want held %v", held, parameter, want)
	}
}

const guardLow = 0.45 // GiB free: under the 0.5 GiB reserve, over three quarters of it

func TestADatabaseGoesReadOnlyOnTheSecondLowReading(t *testing.T) {
	lab := newGuardLab(t)
	lab.disk.availableKiB = kib(guardLow)
	lab.looks(1)
	lab.wantHeld(false)
	lab.looks(1)
	lab.wantHeld(true)
	lab.disk.sizeKiB = guardDiskSizeKiB + kib(0.97) // the extra gigabyte arrives
	lab.disk.availableKiB += kib(0.97)
	lab.looks(1)
	if got := lab.notices.last(); got != (heldNotice{held: true, rescued: true}) {
		t.Fatalf("owners told %+v", got)
	}
	script := strings.Join(lab.mock.ExecStdin, "\n")
	for _, login := range []string{"'postgres'", "'auth_admin'", "'cdc_watcher'", "'excalibase_scheduler'"} {
		if !strings.Contains(script, login) {
			t.Errorf("%s is not kept writable:\n%s", login, script)
		}
	}
	if strings.Contains(script, "'excalibase_app'") {
		t.Error("the customer's login was kept writable")
	}
}

func TestUnderHalfTheMarkOneReadingIsEnough(t *testing.T) {
	lab := newGuardLab(t)
	lab.disk.availableKiB = kib(0.3)
	lab.looks(1)
	lab.wantHeld(true)
}

func TestARoomyDiskIsLeftAlone(t *testing.T) {
	lab := newGuardLab(t)
	lab.disk.availableKiB = kib(0.8)
	lab.looks(3)
	lab.wantHeld(false)
}

func TestAMissedReadingChangesNothingAndKeepsTheCount(t *testing.T) {
	for name, miss := range map[string]func(*guardDisk){
		"exec fails": func(d *guardDisk) { d.readErr = errors.New("pod is gone") },
		"garbled":    func(d *guardDisk) { d.garbled = true },
	} {
		t.Run(name, func(t *testing.T) {
			lab := newGuardLab(t)
			lab.disk.availableKiB = kib(guardLow)
			lab.looks(1)
			miss(lab.disk)
			if err := lab.look(); err == nil {
				t.Fatal("no error for a reading that could not be taken")
			}
			lab.wantHeld(false)
			lab.disk.readErr, lab.disk.garbled = nil, false
			lab.looks(1)
			lab.wantHeld(true) // the reading before the miss still counts
		})
	}
}

func TestAnOldReadingDoesNotCountTowardsTwo(t *testing.T) {
	lab := newGuardLab(t)
	lab.disk.availableKiB = kib(guardLow)
	lab.looks(1)
	lab.clock = lab.clock.Add(5 * time.Minute)
	lab.looks(1)
	lab.wantHeld(false)
}

func TestWritesComeBackOnlyWithRoomTwiceAndAfterTheHold(t *testing.T) {
	lab := newGuardLab(t)
	lab.disk.availableKiB = kib(0.3)
	lab.looks(1)

	lab.disk.availableKiB = kib(0.6) // over the mark, under 1.5 times it
	lab.clock = lab.clock.Add(time.Hour)
	lab.looks(3)
	lab.wantHeld(true)

	lab.disk.availableKiB = kib(3)
	lab.looks(1)
	lab.wantHeld(true)
	lab.looks(1)
	lab.wantHeld(false)
	if got := lab.notices.last(); got.held {
		t.Fatalf("owners still told read-only: %+v", got)
	}
}

func TestTheHoldLastsTenMinutes(t *testing.T) {
	lab := newGuardLab(t)
	lab.disk.availableKiB = kib(0.3)
	lab.looks(1)
	lab.disk.availableKiB = kib(3)
	lab.looks(5)
	lab.wantHeld(true)
}

func TestAMissedReadingNeverLiftsTheHold(t *testing.T) {
	lab := newGuardLab(t)
	lab.disk.availableKiB = kib(0.3)
	lab.looks(1)
	lab.clock = lab.clock.Add(time.Hour)
	lab.disk.availableKiB = kib(3)
	lab.looks(1)
	lab.disk.readErr = errors.New("api down")
	if err := lab.look(); err == nil {
		t.Fatal("no error")
	}
	lab.disk.readErr = nil
	lab.looks(1)
	lab.wantHeld(true)
}

func TestWritingTransactionsAreEndedOnceOnTheNextLook(t *testing.T) {
	lab := newGuardLab(t)
	lab.disk.availableKiB = kib(0.3)
	lab.looks(1)
	ended := func() int { return strings.Count(strings.Join(lab.mock.ExecStdin, "\n"), "backend_xid IS NOT NULL") }
	if ended() != 0 {
		t.Fatal("ended before the setting was reloaded")
	}
	lab.looks(3)
	if ended() != 1 {
		t.Fatalf("ended %d times", ended())
	}
}

func TestADiskFilledByWaitingBackupsIsOurs(t *testing.T) {
	lab := newGuardLab(t)
	lab.disk.availableKiB = kib(0.3)
	lab.disk.waiting = 100 // 1.6 GiB of WAL waiting for upload
	lab.disk.archiver = "900|40|t"
	lab.looks(1)
	if state, _ := lab.held(); !state.Uploads {
		t.Fatal("not marked as an upload problem")
	}
	if got := lab.notices.last(); got != (heldNotice{held: true, uploads: true}) {
		t.Fatalf("owners told %+v", got)
	}
	open := lab.alerts.GetActiveAlertsForProject("")
	if len(open) != 1 || !strings.HasPrefix(open[0].Metric, staffDiskMetric) {
		t.Fatalf("staff alerts %+v", open)
	}
}

func TestADiskTheCustomerFilledRaisesNoStaffAlert(t *testing.T) {
	lab := newGuardLab(t)
	lab.disk.availableKiB = kib(0.3)
	lab.disk.waiting = 3
	lab.looks(1)
	if state, _ := lab.held(); state.Uploads {
		t.Fatal("marked as an upload problem")
	}
	if open := lab.alerts.GetActiveAlertsForProject(""); len(open) != 0 {
		t.Fatalf("staff alerts %+v", open)
	}
}

func TestAProjectAnotherOperationHoldsIsLookedAtAgain(t *testing.T) {
	lab := newGuardLab(t)
	lab.disk.availableKiB = kib(0.3)
	release, claimed, err := lab.svc.claimer().Claim(context.Background(), testOpsDB, OperationResize)
	if err != nil || !claimed {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	lab.looks(1)
	lab.wantHeld(false)
	release()
	lab.looks(1)
	lab.wantHeld(true)
}

func TestAnExistingFreeDatabaseGetsTheTemporaryFileCap(t *testing.T) {
	lab := newGuardLab(t)
	cluster := opsCluster(t, lab.mock)
	bare, _ := k8s.WithTempFileLimit(cluster, "")
	if err := lab.mock.UpdateCRD(context.Background(), k8s.CNPGClusterGVR, testOpsDBNS, bare); err != nil {
		t.Fatal(err)
	}
	lab.looks(1)
	if got := clusterField(t, opsCluster(t, lab.mock), "postgresql", "parameters", "temp_file_limit"); got != "512MB" {
		t.Fatalf("temp_file_limit %q", got)
	}
}

func TestOnlyRunningPostgresDatabasesAreWatched(t *testing.T) {
	guard := NewDiskGuard(nil, nil, nil)
	free := func() domain.DatabaseInstance {
		return domain.DatabaseInstance{ProjectID: "p", Namespace: "n", DBType: domain.PostgreSQL, Tier: domain.Free, Status: string(domain.StatusActive)}
	}
	watched := free()
	if !guard.Guards(&watched) {
		t.Fatal("a running Free database is not watched")
	}
	for name, change := range map[string]func(*domain.DatabaseInstance){
		"paused":      func(i *domain.DatabaseInstance) { i.Status = string(domain.StatusPaused) },
		"mysql":       func(i *domain.DatabaseInstance) { i.DBType = domain.MySQL },
		"single host": func(i *domain.DatabaseInstance) { i.DeploymentMode = domain.ModeDocker },
		"replica":     func(i *domain.DatabaseInstance) { i.Kind = domain.KindReadReplica },
		"no database": func(i *domain.DatabaseInstance) { i.NoDatabase = true },
	} {
		inst := free()
		change(&inst)
		if guard.Guards(&inst) {
			t.Errorf("%s is watched", name)
		}
	}
}

func TestSampleLooksAtTheDueDatabases(t *testing.T) {
	lab := newGuardLab(t)
	lab.disk.availableKiB = kib(0.3)
	lab.guard.Sample(context.Background())
	lab.guard.passes.Wait()
	lab.wantHeld(true)
	before := len(lab.mock.ExecCommands)
	lab.guard.Sample(context.Background())
	lab.guard.passes.Wait()
	if len(lab.mock.ExecCommands) != before {
		t.Fatal("looked again before it was due")
	}
}

// A young database's WAL is small and grows to a gigabyte, also after the writes stop: that room is
// not the customer's to fill.
func TestTheRoomTheWALHasStillToTakeIsKept(t *testing.T) {
	lab := newGuardLab(t)
	lab.disk.availableKiB, lab.disk.walKiB = kib(0.8), kib(0.1)
	lab.looks(2)
	lab.wantHeld(true)
}

func TestThePlatformsOpenSessionsAreReconnectedBeforeTheHold(t *testing.T) {
	lab := newGuardLab(t)
	lab.disk.availableKiB = kib(0.3)
	lab.looks(1)
	script := strings.Join(lab.mock.ExecStdin, "\n")
	for _, want := range []string{"a.usename = ANY (ARRAY['auth_admin', 'cdc_watcher', 'excalibase_scheduler']::text[])", "'cnpg-instance-manager'"} {
		if !strings.Contains(script, want) {
			t.Errorf("missing %q:\n%s", want, script)
		}
	}
}

func (l *guardLab) moveTo(tier domain.TierType) {
	l.t.Helper()
	inst, err := l.svc.store.FindByProjectID(testOpsDB)
	if err != nil {
		l.t.Fatal(err)
	}
	inst.Tier = tier
	if err := l.svc.store.Update(inst); err != nil {
		l.t.Fatal(err)
	}
}

// The mail tells a customer to move to a bigger plan. That has to end the hold.
func TestAReadOnlyDatabaseMovedToAPaidPlanTakesWritesOnceThereIsRoom(t *testing.T) {
	lab := newGuardLab(t)
	lab.disk.availableKiB = kib(0.3)
	lab.looks(2)
	lab.wantHeld(true)
	// The server was down during the plan change, or the change was made elsewhere: the next look ends it.
	lab.moveTo(domain.Standard)
	lab.disk.readErr = errors.New("not read for a paid database")
	lab.looks(1)
	lab.wantHeld(false)
	if got := lab.notices.last(); got.held {
		t.Fatal("the owners' warning stayed open")
	}
}

func TestAPaidDatabaseIsNeverHeld(t *testing.T) {
	lab := newGuardLab(t)
	lab.moveTo(domain.Standard)
	lab.disk.availableKiB = kib(0.1)
	lab.looks(5)
	lab.wantHeld(false)
	if len(lab.mock.ExecStdin) != 0 || lab.guard.due(testOpsDB) {
		t.Fatalf("a paid database was touched or is looked at every time: %v", lab.mock.ExecStdin)
	}
}

func TestADocumentDatabaseMovedToAPaidPlanIsLiftedToo(t *testing.T) {
	lab := newGuardLab(t)
	lab.disk.availableKiB = kib(0.3)
	lab.looks(2)
	inst, err := lab.svc.store.FindByProjectID(testOpsDB)
	if err != nil {
		t.Fatal(err)
	}
	inst.DocumentDB, inst.Tier = true, domain.Standard
	if err := lab.svc.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	lab.looks(1)
	lab.wantHeld(false)
}

// MySQL has no hold, on any plan.
func TestAMySQLDatabaseIsNotWatchedOnAnyPlan(t *testing.T) {
	guard := NewDiskGuard(nil, nil, nil)
	for _, tier := range []domain.TierType{domain.Free, domain.Standard} {
		if guard.Guards(&domain.DatabaseInstance{ProjectID: "p", Namespace: "n", DBType: domain.MySQL, Tier: tier, Status: string(domain.StatusActive)}) {
			t.Errorf("MySQL on %s is watched", tier)
		}
	}
}

func TestMovingToAPaidPlanEndsTheHoldAtOnce(t *testing.T) {
	lab := newGuardLab(t)
	lab.disk.availableKiB = kib(0.3)
	lab.looks(2)
	lab.wantHeld(true)
	setOrgTier(lab.svc, "org1", domain.Standard)
	if err := lab.svc.ApplyOrgTier(context.Background(), testOpsDB, domain.Standard, AcceptRestart); err != nil {
		t.Fatal(err)
	}
	lab.wantHeld(false)
}

func TestAPlanChangeThatCannotBeRecordedKeepsTheHold(t *testing.T) {
	lab := newGuardLab(t)
	lab.disk.availableKiB = kib(0.3)
	lab.looks(2)
	held := opsCluster(t, lab.mock)
	if err := lab.mock.UpdateCRD(context.Background(), k8s.CNPGClusterGVR, testOpsDBNS, k8s.WithoutDiskReadOnly(held)); err != nil {
		t.Fatal(err)
	}
	inst, err := lab.svc.store.FindByProjectID(testOpsDB)
	if err != nil {
		t.Fatal(err)
	}
	if err := lab.svc.restoreSizing(context.Background(), inst, held); err != nil {
		t.Fatal(err)
	}
	lab.wantHeld(true)
}

// The extra gigabyte is once in the database's life, also across a plan and back.
func TestBackOnFreeOverTheLimitItIsHeldAgainAndGivenNothingMore(t *testing.T) {
	lab := newRescueLab(t)
	lab.disk.availableKiB = kib(0.3)
	lab.looks(1)
	lab.moveTo(domain.Standard)
	lab.looks(1)
	lab.wantHeld(false)
	lab.moveTo(domain.Free)
	lab.clock = lab.clock.Add(guardIdle)
	lab.looks(2)
	lab.wantHeld(true)
	lab.wantDisks("6Gi")
}

func TestAHungReadDoesNotHoldUpTheOthersOrTheNextPass(t *testing.T) {
	lab := newGuardLab(t)
	release := make(chan struct{})
	defer close(release)
	lab.mock.ExecAnswer = func(cmd []string) (string, error) {
		<-release
		return lab.disk.answer(cmd)
	}
	done := make(chan struct{})
	go func() {
		lab.guard.Sample(context.Background())
		lab.guard.Sample(context.Background())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the pass waited for a read that does not return")
	}
}

func TestEachReadHasItsOwnDeadline(t *testing.T) {
	ctx, cancel := readContext(context.Background())
	defer cancel()
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 10*time.Second {
		t.Fatalf("deadline %v %v", deadline, ok)
	}
}

// The platform's logins are set writable again while a hold lasts: hold and logins go together.
func TestAHeldDatabaseHasItsPlatformLoginsSetAgain(t *testing.T) {
	lab := newGuardLab(t)
	lab.disk.availableKiB = kib(0.3)
	lab.looks(2)
	writes := func() int {
		return strings.Count(strings.Join(lab.mock.ExecStdin, "\n"), "SET default_transaction_read_only = off")
	}
	before := writes()
	lab.clock = lab.clock.Add(2 * time.Minute)
	lab.looks(2)
	if writes() != before+1 {
		t.Fatalf("set %d times more", writes()-before)
	}
}

// The customer is warned at 80 % and held only when the volume is about to run out.
func TestADiskAtEightyPercentIsNotHeld(t *testing.T) {
	lab := newGuardLab(t)
	lab.disk.availableKiB = guardDiskSizeKiB * 18 / 100
	lab.looks(3)
	lab.wantHeld(false)
}
