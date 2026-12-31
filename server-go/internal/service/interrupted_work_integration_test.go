//go:build integration

package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// countingPauser counts who stops the database at the same moment.
type countingPauser struct {
	dyingPauser
	mu           sync.Mutex
	now, most, n int
}

func (p *countingPauser) Pause(context.Context, string, string) error {
	p.mu.Lock()
	p.now++
	p.n++
	p.most = max(p.most, p.now)
	p.mu.Unlock()
	time.Sleep(200 * time.Millisecond)
	p.mu.Lock()
	p.now--
	p.mu.Unlock()
	return nil
}

// Two servers on one real platform database: while the first is alive its lease keeps the second out; when its
// session ends, as it does when the server is killed, both look at once and one of them finishes, once.
func TestTwoServersFinishAnInterruptedPauseOnce(t *testing.T) {
	ctx, platform := context.Background(), startPlatformPostgres(t)
	pauser := &countingPauser{dyingPauser: dyingPauser{&dyingServer{}}}
	server := func() *InterruptedWork {
		s := NewPauseService(PauseServiceConfig{Instances: platform, Pausers: map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: pauser},
			Claimer: NewAdvisoryOperationClaimer(platform.LifecycleLock)})
		w := NewInterruptedWork(platform, s, s, nil)
		w.now = func() time.Time { return time.Now().Add(20 * time.Second) }
		return w
	}
	for _, id := range []string{"proj-cut-1", "proj-cut-2", "proj-cut-3"} {
		if err := platform.Create(&domain.DatabaseInstance{ProjectID: id, OrgID: "org-cut", Tier: domain.Free, StorageSize: "5Gi", DeploymentMode: domain.ModeK8s,
			Status: string(domain.StatusPausing), PauseReason: domain.PauseReasonManual, CurrentStep: pauseStepBackup}); err != nil {
			t.Fatal(err)
		}
		if _, claimed, err := NewAdvisoryOperationClaimer(platform.LifecycleLock).Claim(ctx, id, OperationPause); err != nil || !claimed {
			t.Fatal(claimed, err)
		}
	}
	first, second := server(), server()
	first.RunOnce(ctx)
	if pauser.n != 0 {
		t.Fatalf("%d projects with a living server were touched", pauser.n)
	}
	if _, err := platform.DB().ExecContext(ctx, `SELECT pg_terminate_backend(pid, 10000) FROM pg_locks WHERE locktype = 'advisory' AND pid <> pg_backend_pid()`); err != nil {
		t.Fatal(err)
	}
	var both sync.WaitGroup
	for _, w := range []*InterruptedWork{first, second} {
		both.Go(func() { w.RunOnce(ctx) })
	}
	both.Wait()
	first.RunOnce(ctx)
	rows, err := platform.FindAll()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Status != string(domain.StatusPaused) || row.PauseReason != domain.PauseReasonManual {
			t.Errorf("%s is %s (%s)", row.ProjectID, row.Status, row.PauseReason)
		}
	}
	if pauser.n != 3 {
		t.Errorf("3 databases were stopped %d times", pauser.n)
	}
}

// The count that ends a deletion's quick tries is the platform database's own, and a failure starts it again.
func TestABegunAgainDeletionIsCountedInPostgres(t *testing.T) {
	platform := startPlatformPostgres(t)
	if err := platform.Create(&domain.DatabaseInstance{ProjectID: "proj-del", OrgID: "org-cut", Tier: domain.Free, StorageSize: "5Gi",
		DeploymentMode: domain.ModeK8s, Status: "ACTIVE", PauseAttempts: 2}); err != nil {
		t.Fatal(err)
	}
	tries := func() int {
		t.Helper()
		if _, err := platform.BeginDeletion("proj-del", nil); err != nil {
			t.Fatal(err)
		}
		row, err := platform.FindByProjectID("proj-del")
		if err != nil || row == nil {
			t.Fatal(errors.Join(err, errors.New("no row")))
		}
		return row.PauseAttempts
	}
	for want := range 4 {
		if got := tries(); got != want {
			t.Fatalf("counted %d, want %d", got, want)
		}
	}
	if err := platform.RecordDeletionFailure("proj-del", domain.StatusDeleting, "x", "no"); err != nil {
		t.Fatal(err)
	}
	if got := tries(); got != 0 {
		t.Fatalf("after a failure counted %d", got)
	}
}

// failedThreeTimes adds a project whose pause or resume failed as often as InterruptedWork tries it.
func failedThreeTimes(t *testing.T, platform *pgstore.Store, id, status string) {
	t.Helper()
	row := &domain.DatabaseInstance{ProjectID: id, OrgID: "org-cut", Tier: domain.Free, StorageSize: "5Gi", DeploymentMode: domain.ModeK8s,
		Status: status, FailureReason: "it failed", PauseReason: domain.PauseReasonManual}
	if err := platform.Create(row); err != nil {
		t.Fatal(err)
	}
	for range interruptedTries {
		if _, err := platform.RecordPauseAttempt(id, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
}

// On the real database: one server takes the orders of projects that failed three times and stops, or finds no free
// place; another one finishes them at its next look.
func TestAnotherServerFinishesAnOrderAfterThreeFailures(t *testing.T) {
	shortPoolWait(t, 600*time.Millisecond)
	platform := startPlatformPostgres(t)
	server := func() *PauseService {
		p := &slowPauser{up: map[string]bool{}}
		return NewPauseService(PauseServiceConfig{Instances: platform, Claimer: NewAdvisoryOperationClaimer(platform.LifecycleLock),
			Pausers: map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: p}})
	}
	dies, full, other := server(), server(), server()
	dies.SetBackgroundRunner(func(func()) {})
	leave := fullPlaces(t, full)
	defer leave()
	want := map[string]string{}
	for who, s := range map[string]*PauseService{"dies": dies, "full": full} {
		for from, to := range map[string]string{"PAUSING": "PAUSED", "RESUMING": "ACTIVE"} {
			id := who + "-" + to
			want[id] = to
			failedThreeTimes(t, platform, id, from)
			ask := s.StartResume
			if from == "PAUSING" {
				ask = func(ctx context.Context, id string, done func(error)) (bool, error) {
					return s.StartPause(ctx, id, domain.PauseReasonManual, done)
				}
			}
			if started, err := ask(context.Background(), id, nil); !started || err != nil {
				t.Fatal(id, started, err)
			}
		}
	}
	if _, err := platform.DB().ExecContext(context.Background(),
		`SELECT pg_terminate_backend(pid, 10000) FROM pg_locks WHERE locktype = 'advisory' AND pid <> pg_backend_pid()`); err != nil {
		t.Fatal(err)
	}
	passNow(platform, other).RunOnce(context.Background())
	for id, to := range want {
		if got := projectState(platform, id); got != to {
			t.Errorf("%s reads %s", id, got)
		}
	}
}
