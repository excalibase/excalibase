//go:build integration

package main

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// The deletion of an account stops a project without a database on one server, and another one goes on with it.

// quietMail sends nothing.
type quietMail struct{ accountdelete.Notifier }

func (quietMail) CanMail() bool                          { return false }
func (quietMail) AccountDeleted(context.Context, string) {}

// platformServer is one server of the platform, with connections of its own.
type platformServer struct {
	pg       *postgres.Store
	prov     *service.ProvisioningService
	accounts *accountdelete.Service
	// atStop runs once, when this server stops the apps the next time.
	atStop func()
}

func (s *platformServer) RestartFunctionRuntime(context.Context, string) error { return nil }
func (s *platformServer) StopProjectWorkloads(context.Context, string) error {
	if act := s.atStop; act != nil {
		s.atStop = nil
		act()
	}
	return nil
}

type twoServers struct {
	t             *testing.T
	first, second *platformServer
}

func newTwoServers(t *testing.T) *twoServers {
	t.Helper()
	ctx := context.Background()
	pg, dsn := pgstore.NewWithURL(t)
	other, err := postgres.New(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	w := &twoServers{t: t}
	w.must(pg.CreateUser(ctx, &domain.User{ID: leaver, Username: leaver, Email: leaver + "@example.test", PasswordHash: "x", Role: "user", Active: true}))
	w.must(pg.CreateOrg(ctx, &domain.Org{ID: leaverOrg, Name: leaverOrg, Slug: leaverOrg, Tier: "FREE", OwnerID: leaver}))
	w.must(pg.Create(&domain.DatabaseInstance{ProjectID: leaverDB, OrgID: leaverOrg, Status: string(domain.StatusActive), NoDatabase: true,
		DBType: domain.PostgreSQL, DeploymentMode: domain.ModeK8s, Namespace: "ns-leaver"}))
	cluster := k8s.NewMockClient()
	w.first, w.second = newPlatformServer(pg, cluster), newPlatformServer(other, cluster)
	now := time.Now().UTC()
	_, err = accountdelete.NewPostgresStore(pg.DB()).RequestDeletion(ctx, accountdelete.Request{UserID: leaver,
		RequestedBy: accountdelete.RequestedBySelf, Now: now, DueAt: now.Add(accountdelete.GracePeriod), CancelHash: accountdelete.HashToken(cancelToken)})
	w.must(err)
	return w
}

func newPlatformServer(pg *postgres.Store, cluster *k8s.MockClient) *platformServer {
	s := &platformServer{pg: pg}
	claimer := service.NewAdvisoryOperationClaimer(pg.LifecycleLock)
	s.prov = service.NewProvisioningService(pg, provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(cluster, "")), cluster)
	s.prov.SetOperationClaimer(claimer)
	s.prov.SetContainerStore(pg)
	s.prov.SetOrgStore(pg)
	s.prov.SetProjectWorkloadStopper(s)
	pause := service.NewPauseService(service.PauseServiceConfig{Instances: pg,
		Pausers: map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: &cancelPauser{}}, Backups: &cancelBackups{status: "COMPLETED"},
		Claimer: claimer, Poller: provisioner.Poller{Interval: time.Millisecond, Timeout: 20 * time.Millisecond}})
	wireDeletionPause(s.prov, pause)
	store := accountdelete.NewPostgresStore(pg.DB())
	pause.SetAccountDeletions(store)
	s.accounts = accountdelete.NewService(accountdelete.Deps{Store: store, Projects: projectLifecycle{prov: s.prov, store: pg}, Notifier: quietMail{}})
	return s
}

func (w *twoServers) must(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

func (w *twoServers) exec(query string) {
	w.t.Helper()
	_, err := w.second.pg.DB().Exec(query)
	w.must(err)
}

// loseLease ends the session that holds the project's lease.
func (w *twoServers) loseLease() {
	var ended int
	err := w.second.pg.DB().QueryRow(`SELECT count(*) FROM (SELECT pg_terminate_backend(pid, 5000) FROM pg_locks WHERE locktype = 'advisory' AND granted
		AND pid <> pg_backend_pid() AND database = (SELECT oid FROM pg_database WHERE datname = current_database())) ended`).Scan(&ended)
	if err != nil || ended == 0 {
		w.t.Errorf("end the lease: %d, %v", ended, err)
	}
}

// accountLeaseRunsOut is the time a lost or slow server's hold on the account takes to end.
func (w *twoServers) accountLeaseRunsOut() {
	w.exec(`UPDATE account_deletions SET busy_until = now() - interval '1 minute', busy_since = now() - interval '1 day'`)
}

// stopOnFirst is the account's deletion on the first server, with act as the apps stop.
func (w *twoServers) stopOnFirst(act func()) {
	w.first.atStop = act
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.first.accounts.RunDue(context.Background())
	}()
	<-done
}

func (w *twoServers) cancel() {
	if _, err := w.second.accounts.Cancel(context.Background(), cancelToken); err != nil {
		w.t.Errorf("cancel: %v", err)
	}
}

// pass is what both servers do from time to time, side by side. It answers what was deleted.
func (w *twoServers) pass() (deleted []string, purged int) {
	var wait sync.WaitGroup
	var mu sync.Mutex
	for _, s := range []*platformServer{w.first, w.second} {
		wait.Add(1)
		go func() {
			defer wait.Done()
			accounts := s.accounts.RunDue(context.Background())
			gone := s.prov.RunDueDeletions(context.Background()).Deleted
			mu.Lock()
			defer mu.Unlock()
			deleted, purged = append(deleted, gone...), purged+accounts.Purged
		}()
	}
	wait.Wait()
	return deleted, purged
}

func (w *twoServers) row() *domain.DatabaseInstance {
	w.t.Helper()
	inst, err := w.second.pg.FindByProjectID(leaverDB)
	w.must(err)
	return inst
}

func (w *twoServers) graceIsOver() {
	w.exec(`UPDATE database_instances SET deletion_due_at = now() - interval '1 minute' WHERE deletion_due_at IS NOT NULL`)
}

func TestCancel_BringsAProjectBackThatChangedServers(t *testing.T) {
	losses := map[string]func(*twoServers) func(){
		"the lease was lost": func(w *twoServers) func() { return w.loseLease },
		"the server was lost": func(w *twoServers) func() {
			return func() { runtime.Goexit() }
		},
	}
	sweep := func(w *twoServers) { w.second.prov.RunDueDeletions(context.Background()) }
	moments := map[string]func(*twoServers){
		"before the other server looks":     func(w *twoServers) { w.cancel() },
		"after the other server scheduled":  func(w *twoServers) { sweep(w); w.cancel() },
		"while the other server stops apps": func(w *twoServers) { w.second.atStop = w.cancel; sweep(w) },
		"as the other server looks": func(w *twoServers) {
			done := make(chan struct{})
			go func() { defer close(done); w.first.prov.RunDueDeletions(context.Background()) }()
			w.cancel()
			<-done
		},
	}
	for how, loss := range losses {
		for when, moment := range moments {
			t.Run(how+", cancelled "+when, func(t *testing.T) {
				w := newTwoServers(t)
				w.stopOnFirst(loss(w))
				w.accountLeaseRunsOut()
				if inst := w.row(); inst.Status != string(domain.StatusActive) || inst.PauseReason != service.PauseReasonDeletion {
					t.Fatalf("status %s, reason %q; want the deletion on record and not scheduled", inst.Status, inst.PauseReason)
				}
				moment(w)
				w.requireBackForGood()
			})
		}
	}
	for name, atStop := range map[string]func(*twoServers){
		"cancelled while the first server stops apps": func(w *twoServers) { w.accountLeaseRunsOut(); w.cancel() },
		"cancelled, and then the lease was lost":      func(w *twoServers) { w.accountLeaseRunsOut(); w.cancel(); w.loseLease() },
	} {
		t.Run(name, func(t *testing.T) {
			w := newTwoServers(t)
			w.stopOnFirst(func() { atStop(w) })
			w.requireBackForGood()
		})
	}
}

// requireBackForGood has the 7 days pass: the project is in use and nothing of a deletion is left.
func (w *twoServers) requireBackForGood() {
	w.t.Helper()
	for range 3 {
		w.pass()
	}
	w.graceIsOver()
	deleted, purged := w.pass()
	inst := w.row()
	if inst == nil || len(deleted) != 0 || purged != 0 {
		w.t.Fatalf("deleted %v, accounts purged %d, row %v; the customer cancelled", deleted, purged, inst)
	}
	if inst.Status != string(domain.StatusActive) || inst.PauseReason != "" || inst.DeletionScheduledAt != nil || inst.DeletionDueAt != nil {
		w.t.Fatalf("status %s, reason %q, asked for at %v, due %v; want it in use", inst.Status, inst.PauseReason, inst.DeletionScheduledAt, inst.DeletionDueAt)
	}
}

// Without a cancel the project waits for the account's day, which the customer may still cancel until then. On that day
// the project and the account go, each once.
func TestAnAccountsProjectThatChangedServersIsDeletedOnce(t *testing.T) {
	w := newTwoServers(t)
	w.stopOnFirst(w.loseLease)
	w.pass()
	if inst := w.row(); inst.Status != string(domain.StatusPendingDeletion) {
		t.Fatalf("status %s, want PENDING_DELETION", inst.Status)
	}
	w.graceIsOver()
	if deleted, purged := w.pass(); len(deleted) != 0 || purged != 0 || w.row() == nil {
		t.Fatalf("deleted %v, accounts purged %d before the account's day", deleted, purged)
	}
	w.exec(`UPDATE account_deletions SET due_at = now() - interval '1 minute'`)
	var deleted []string
	accounts := 0
	for range 4 {
		gone, purged := w.pass()
		deleted, accounts = append(deleted, gone...), accounts+purged
	}
	if !slices.Equal(deleted, []string{leaverDB}) || accounts != 1 || w.row() != nil {
		t.Fatalf("deleted %v, accounts purged %d, project gone %t; want each once", deleted, accounts, w.row() == nil)
	}
	if _, err := w.second.accounts.Cancel(context.Background(), cancelToken); !errors.Is(err, accountdelete.ErrTokenInvalid) {
		t.Fatalf("a cancel after the end: %v", err)
	}
}
