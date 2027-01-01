//go:build integration

package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

const DeleteOrgID, DeleteOwnerID = "org-del", "owner-del"

// DeleteWorld is two servers on one real Postgres. Cluster, vault and bucket are stand-ins both share.
type DeleteWorld struct {
	T                   *testing.T
	First, Second       *ProvisioningService
	FirstPG, SecondPG   *postgres.Store
	Cluster             *k8s.MockClient
	Apps                *DeleteApps
	Bucket              *fakeObjectDeleter
	mu                  sync.Mutex
	asked, given, CutAt int
	CutRelease          int
	dead                bool
	URL                 string
	OrgDeletes          func(context.Context) // the second server's pass
}

// DeleteApps stands in for the apps of both servers.
type DeleteApps struct {
	mu    sync.Mutex
	Stops int
	First func() // what the first stop does
}

func (a *DeleteApps) StopProjectWorkloads(context.Context, string) error {
	a.mu.Lock()
	a.Stops++
	act := a.First
	a.First = nil
	a.mu.Unlock()
	if act != nil {
		act()
	}
	return nil
}
func (a *DeleteApps) RestartFunctionRuntime(context.Context, string) error { return nil }

func NewDeleteWorld(t *testing.T, projects int) (*DeleteWorld, []string) {
	t.Helper()
	ctx := context.Background()
	second, url := pgstore.NewWithURL(t)
	first, err := postgres.New(url + "&application_name=first")
	if err != nil {
		t.Fatal(err)
	}
	w := &DeleteWorld{T: t, URL: url, FirstPG: first, SecondPG: second, Apps: &DeleteApps{}, CutAt: -1}
	err = errors.Join(
		second.CreateUser(ctx, &domain.User{ID: DeleteOwnerID, Username: DeleteOwnerID, Email: DeleteOwnerID + "@example.test", PasswordHash: "x", Role: "user", Active: true}),
		second.CreateOrg(ctx, &domain.Org{ID: DeleteOrgID, Name: DeleteOrgID, Slug: DeleteOrgID, Tier: "ENTERPRISE", OwnerID: DeleteOwnerID}))
	if err != nil {
		t.Fatal(err)
	}
	w.First, w.Cluster = containerServiceOn(t, first)
	w.Second = NewProvisioningService(second, provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(w.Cluster, "")), w.Cluster)
	w.Second.SetVault(w.First.vault)
	withBackupTarget(t, w.Second)
	w.Second.flags = features.NewStatic()
	w.Second.SetContainerStore(second)
	var ids []string
	w.First.SetOrgStore(first)
	w.Second.SetOrgStore(second)
	for i := range projects {
		made, err := w.First.Provision(ctx, domain.ProvisioningRequest{ProjectName: "shop-" + string(rune('a'+i)), OrgID: DeleteOrgID, OwnerID: DeleteOwnerID, DBType: domain.PostgreSQL, PostgresVersion: "17"})
		if err != nil || made.Status != rowActive {
			t.Fatalf("setup: %+v %v", made, err)
		}
		unprotect(t, second, made.ProjectID)
		ids = append(ids, made.ProjectID)
	}
	w.Bucket = newFakeObjectDeleter(ids[0] + "/cloud/base/b1/data.tar.gz")
	for svc, pg := range map[*ProvisioningService]*postgres.Store{w.First: first, w.Second: second} {
		svc.SetBackupPurger(newTestPurger(w.Bucket))
		svc.SetRetainedBackupStore(pg)
		svc.SetProjectWorkloadStopper(w.Apps)
		svc.SetDeletionPauser(&stoppingPauser{store: pg})
	}
	w.First.SetOperationClaimer(&orgCutClaimer{w, NewAdvisoryOperationClaimer(first.LifecycleLock)})
	w.Second.SetOperationClaimer(NewAdvisoryOperationClaimer(second.LifecycleLock))
	return w, ids
}

// ServerOn is one more server on the same world.
func (w *DeleteWorld) ServerOn(pg *postgres.Store) *ProvisioningService {
	s := NewProvisioningService(pg, provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(w.Cluster, "")), w.Cluster)
	s.SetVault(w.First.vault)
	withBackupTarget(w.T, s)
	s.flags = features.NewStatic()
	s.SetContainerStore(pg)
	s.SetOrgStore(pg)
	s.SetBackupPurger(newTestPurger(w.Bucket))
	s.SetRetainedBackupStore(pg)
	s.SetProjectWorkloadStopper(w.Apps)
	s.SetDeletionPauser(&stoppingPauser{store: pg})
	s.SetOperationClaimer(NewAdvisoryOperationClaimer(pg.LifecycleLock))
	return s
}

// OnClaim is the real claimer; it does something once it has given the nth lease.
func OnClaim(pg *postgres.Store, nth int, do func()) ProjectOperationClaimer {
	return &nthClaim{real: NewAdvisoryOperationClaimer(pg.LifecycleLock), left: nth, do: do}
}

type nthClaim struct {
	real ProjectOperationClaimer
	mu   sync.Mutex
	left int
	do   func()
}

func (c *nthClaim) Claim(ctx context.Context, id string, op ProjectOperation) (func(), bool, error) {
	release, got, err := c.real.Claim(ctx, id, op)
	c.mu.Lock()
	c.left--
	now := c.left == 0
	c.mu.Unlock()
	if now {
		c.do()
	}
	return release, got, err
}

// Cut is the death of the first server for the database: its stores close and all its sessions end.
func (w *DeleteWorld) Cut() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.dead {
		return
	}
	w.dead = true
	_ = w.FirstPG.Close()
	if _, err := w.SecondPG.DB().Exec(`SELECT pg_terminate_backend(pid, 5000) FROM pg_stat_activity WHERE application_name = 'first' AND datname = current_database()`); err != nil {
		w.T.Error(err)
	}
}
func (w *DeleteWorld) Dead() bool { w.mu.Lock(); defer w.mu.Unlock(); return w.dead }
func (w *DeleteWorld) Asked() int { w.mu.Lock(); defer w.mu.Unlock(); return w.asked }

// orgCutClaimer is the real claimer; it counts the questions a run asks before each step and each write, and cuts at one.
type orgCutClaimer struct {
	w    *DeleteWorld
	real ProjectOperationClaimer
}

func (c *orgCutClaimer) Claim(ctx context.Context, id string, op ProjectOperation) (func(), bool, error) {
	inner := watchLease(ctx)
	release, got, err := c.real.Claim(inner, id, op)
	if err != nil || !got {
		return release, got, err
	}
	noteLease(ctx, func(context.Context) bool {
		c.w.mu.Lock()
		now := c.w.asked == c.w.CutAt
		c.w.asked++
		c.w.mu.Unlock()
		if now {
			c.w.Cut()
		}
		return ownLeaseAlive(inner)
	})
	return func() {
		release()
		c.w.mu.Lock()
		c.w.given++
		now := c.w.given == c.w.CutRelease
		c.w.mu.Unlock()
		if now {
			c.w.Cut()
		}
	}, true, nil
}

// Pass is what the second server's regular passes do, a day later: interrupted work and the deletion sweep.
func (w *DeleteWorld) Pass() {
	later := func() time.Time { return time.Now().Add(24 * time.Hour) }
	w.Second.SetDeletionClock(later)
	defer w.Second.SetDeletionClock(nil)
	work := NewInterruptedWork(w.SecondPG, nil, nil, w.Second)
	work.now = later
	work.SetOrgDeletes(w.OrgDeletes)
	for range 5 {
		work.RunOnce(context.Background())
		w.Second.RunDueDeletions(context.Background())
	}
}

// State is what the database says of each project, "GONE" for none.
func (w *DeleteWorld) State(ids []string) string {
	var out []string
	for _, id := range ids {
		row, err := w.SecondPG.FindByProjectID(id)
		switch {
		case err != nil:
			out = append(out, err.Error())
		case row == nil:
			out = append(out, "GONE")
		default:
			s := row.Status
			if row.DeletionError != "" {
				s += "(" + row.DeletionError + ")"
			}
			out = append(out, s)
		}
	}
	return strings.Join(out, " ")
}

func (w *DeleteWorld) Count(query string) int {
	var n int
	if err := w.SecondPG.DB().QueryRow(query).Scan(&n); err != nil {
		w.T.Error(err)
	}
	return n
}
