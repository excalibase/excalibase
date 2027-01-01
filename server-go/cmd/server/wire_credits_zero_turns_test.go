package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/creditzero"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// slowDatabases holds the stop or start of a database back until its channel closes.
type slowDatabases map[string]chan struct{}

func (s slowDatabases) wait(projectID string) error {
	if until := s[projectID]; until != nil {
		<-until
	}
	return nil
}

func (s slowDatabases) StopReplication(context.Context, string, string) error { return nil }
func (s slowDatabases) Pause(_ context.Context, _, projectID string) error    { return s.wait(projectID) }
func (s slowDatabases) Resume(_ context.Context, _, projectID string) error   { return s.wait(projectID) }
func (s slowDatabases) WorkloadStopped(context.Context, string, string) (bool, error) {
	return true, nil
}

// creditOverRealPauses is what startCreditZero wires, over the real pause service with leaseConns connections.
func creditOverRealPauses(t *testing.T, slow slowDatabases, leaseConns int, status map[string]string) (creditZeroWorkloads, *service.PauseService, storage.InstanceStore) {
	t.Helper()
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for id, state := range status {
		if err := store.Create(&domain.DatabaseInstance{ProjectID: id, OrgID: "org-" + id, Status: state, Tier: domain.Free, DeploymentMode: domain.ModeK8s, PauseReason: domain.PauseReasonCredits}); err != nil {
			t.Fatal(err)
		}
	}
	pauses := service.NewPauseService(service.PauseServiceConfig{Instances: store, Pausers: map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: slow}})
	pauses.SetLeaseConns(leaseConns)
	return creditZeroWorkloads{databases: databasePauser{pauses}}, pauses, store
}

func reads(t *testing.T, store storage.InstanceStore, projectID string) string {
	t.Helper()
	inst, err := store.FindByProjectID(projectID)
	if err != nil {
		t.Fatal(err)
	}
	return inst.Status
}

func creditDatabase(id string) creditzero.Paused {
	return creditzero.Paused{Kind: creditzero.KindDatabase, ProjectID: id, ServiceID: id}
}

func TestCreditTurnsLeaveHalfOfThePlacesToClicks(t *testing.T) {
	for conns, want := range map[int]int{2: 1, 3: 1, 4: 1, 6: 2, 8: 3, 10: 3, 50: 3} {
		if got := creditTurns(conns); got != want {
			t.Errorf("%d lease connections: %d turns, want %d", conns, got, want)
		}
	}
}

// As many databases as credit has turns never stop; the customers' own clicks still find their places.
func TestAllCreditTurnsTakenLeavesRoomForClicks(t *testing.T) {
	const leaseConns = 10
	end, slow, status := make(chan struct{}), slowDatabases{}, map[string]string{}
	turns := creditTurns(leaseConns)
	for i := range turns {
		id := fmt.Sprintf("stuck-%d", i)
		slow[id], status[id] = end, "ACTIVE"
	}
	for i := range 4 {
		status[fmt.Sprintf("click-%d", i)] = "PAUSED"
	}
	work, pauses, store := creditOverRealPauses(t, slow, leaseConns, status)
	ended := make(chan error, turns)
	for i := range turns {
		go func() { ended <- work.Pause(context.Background(), creditDatabase(fmt.Sprintf("stuck-%d", i)), noCheck) }()
	}
	for i := range turns {
		for limit := time.Now().Add(5 * time.Second); reads(t, store, fmt.Sprintf("stuck-%d", i)) != string(domain.StatusPausing); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(limit) {
				t.Fatal("a credit pause never began")
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for i := range 4 {
		if err := pauses.Resume(ctx, fmt.Sprintf("click-%d", i)); err != nil {
			t.Errorf("click %d: %v", i, err)
		}
	}
	close(end)
	for range turns {
		if err := <-ended; err != nil {
			t.Error(err)
		}
	}
}

// The wait of a credit resume has an end, the resume itself has not: it takes longer here than it may wait.
func TestACreditResumeWaitsShortlyAndRunsToItsEnd(t *testing.T) {
	end, slowly := make(chan struct{}), make(chan struct{})
	work, pauses, store := creditOverRealPauses(t, slowDatabases{"click": end, "credit": slowly}, 3, map[string]string{"click": "PAUSED", "credit": "PAUSED"})
	click := make(chan error, 1)
	go func() { click <- pauses.Resume(context.Background(), "click") }()
	for limit := time.Now().Add(5 * time.Second); reads(t, store, "click") != string(domain.StatusResuming); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(limit) {
			t.Fatal("the click never began")
		}
	}
	got := make(chan error, 1)
	resume := func() { got <- work.Resume(context.Background(), creditDatabase("credit")) }
	go resume()
	select {
	case err := <-got:
		if !errors.Is(err, creditzero.ErrNoPlace) || reads(t, store, "credit") != "PAUSED" {
			t.Errorf("%v, reads %s", err, reads(t, store, "credit"))
		}
	case <-time.After(5 * creditResumeWait):
		t.Fatal("it waits for the click to end")
	}
	close(end)
	if err := <-click; err != nil {
		t.Fatal(err)
	}
	go resume()
	time.Sleep(creditResumeWait + 500*time.Millisecond)
	close(slowly)
	if err := <-got; err != nil || reads(t, store, "credit") != "ACTIVE" {
		t.Errorf("%v, reads %s", err, reads(t, store, "credit"))
	}
}

// A full platform is told from a service that failed, for a pause and for a resume, of a database and of an app.
func TestABusyPlatformIsNoFreePlace(t *testing.T) {
	full := fmt.Errorf("%w: no place came free", storage.ErrPoolBusy)
	work := creditZeroWorkloads{apps: &recordedApps{err: full}, databases: &recordedDatabases{err: full}}
	for _, kind := range []string{creditzero.KindApp, creditzero.KindDatabase} {
		row := creditzero.Paused{Kind: kind}
		if err := work.Pause(context.Background(), row, noCheck); !errors.Is(err, creditzero.ErrNoPlace) {
			t.Errorf("pause of a %s: %v", kind, err)
		}
		if err := work.Resume(context.Background(), row); !errors.Is(err, creditzero.ErrNoPlace) {
			t.Errorf("resume of a %s: %v", kind, err)
		}
	}
}
