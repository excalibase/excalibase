//go:build integration

package sshtunnel

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/enforce"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

const liveOrg = "org-live"

// liveRig is the whole control-plane side over a real platform database: the
// real facts, the real authorizer, the shared counter and the session store.
type liveRig struct {
	platform *postgres.Store
	svc      *Service
}

func newLiveRig(t *testing.T, cfg Config) *liveRig {
	t.Helper()
	return seedLiveWith(t, pgstore.New(t), cfg)
}

// seedLive is a live rig over platform with the default roomy limits.
func seedLive(t *testing.T, platform *postgres.Store) *liveRig {
	t.Helper()
	return seedLiveWith(t, platform, roomy())
}

func seedLiveWith(t *testing.T, platform *postgres.Store, cfg Config) *liveRig {
	t.Helper()
	ctx := context.Background()
	verified := time.Now()
	must(t, platform.CreateUser(ctx, &domain.User{ID: userX, Username: userX, Email: "x@example.test", PasswordHash: "x",
		Role: "user", Active: true, EmailVerifiedAt: &verified}))
	must(t, platform.CreateOrg(ctx, &domain.Org{ID: liveOrg, Name: "Live", Slug: "live", Tier: domain.Free, OwnerID: userX}))
	must(t, platform.AddOrgMember(credgen.Unchecked(ctx), &domain.OrgMember{OrgID: liveOrg, UserID: userX, Role: domain.OrgRoleDeveloper, AddedBy: userX}))
	must(t, platform.Create(&domain.DatabaseInstance{ProjectID: projectP, OrgID: liveOrg, Status: "ACTIVE", DBType: domain.PostgreSQL,
		Namespace: "ns-" + projectP, Infra: domain.NewInfraNames(projectP)}))
	if _, _, err := platform.SetSSHTunnelSwitch(ctx, projectP, domain.SSHTunnelSwitch{Enabled: true}, userX); err != nil {
		t.Fatal(err)
	}
	seedKeyRow(t, platform.DB(), keyX, userX)

	facts := NewPostgresFacts(platform.DB(), platform, platform, platform, platform)
	authorizer, err := service.NewSSHAuthorizer(facts, NewBanList(platform), "db.example.test")
	if err != nil {
		t.Fatal(err)
	}
	// The tunnel opens by the person's policies, which the database mirrors from the role they hold.
	authorizer.WithPolicy(enforce.New(enforce.Options{Directory: platform, Grants: platform}))
	svc, err := NewService(authorizer, facts, ratelimit.NewPostgres(platform.DB()), NewPostgresStore(platform.DB()), newGuard(t, NewPostgresEdgeStore(platform.DB())), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return &liveRig{platform: platform, svc: svc}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (r *liveRig) open() Opened {
	return r.svc.Open(context.Background(), service.SSHAuthorizeRequest{KeyID: keyX, Host: projectP + ".db.example.test", Port: domain.SSHPortPostgres, ClientIP: clientAddr})
}

func (r *liveRig) setRole(t *testing.T, role string) {
	t.Helper()
	mustExec(t, r.platform.DB(), `UPDATE org_members SET role = $1 WHERE org_id = $2 AND user_id = $3`, role, liveOrg, userX)
}

// Every call reads live state: flipping the role between two calls changes the answer at once.
func TestLive_EachOpenReadsTheRoleAsItIsNow(t *testing.T) {
	r := newLiveRig(t, roomy())
	first := r.open()
	if !first.Allow || first.UserID != userX || first.InternalPort != domain.SSHPortPostgres {
		t.Fatalf("developer: %+v", first)
	}
	r.setRole(t, domain.OrgRoleViewer)
	if got := r.open(); got.Allow || got.Reason != domain.SSHDenyForbidden {
		t.Fatalf("viewer: %+v", got)
	}
	closeIDs, err := r.svc.Recheck(context.Background(), []string{first.SessionID})
	if err != nil || len(closeIDs) != 1 || closeIDs[0] != first.SessionID {
		t.Fatalf("recheck after the role dropped: %v %v", closeIDs, err)
	}
	r.setRole(t, domain.OrgRoleDeveloper)
	if got := r.open(); !got.Allow {
		t.Fatalf("developer again: %+v", got)
	}
	if err := r.svc.FlushRefusals(context.Background()); err != nil {
		t.Fatal(err)
	}
	var refused int
	if err := r.platform.DB().QueryRow(`SELECT count(*) FROM ssh_auth_events WHERE outcome = 'open_refused' AND key_id = $1 AND user_id = $2 AND reason = 'forbidden'`,
		keyX, userX).Scan(&refused); err != nil || refused != 1 {
		t.Fatalf("refused-open rows %d, %v", refused, err)
	}
}

// Expiry changes no row, so the recheck has to compare expires_at with the clock itself.
func TestLive_ARecheckClosesATunnelWhoseKeyHasExpired(t *testing.T) {
	r := newLiveRig(t, roomy())
	opened := r.open()
	if !opened.Allow {
		t.Fatalf("open: %+v", opened)
	}
	mustExec(t, r.platform.DB(), `UPDATE ssh_keys SET expires_at = now() + interval '2 seconds' WHERE id = $1`, keyX)
	if closeIDs, err := r.svc.Recheck(context.Background(), []string{opened.SessionID}); err != nil || len(closeIDs) != 0 {
		t.Fatalf("before expiry: %v %v", closeIDs, err)
	}
	time.Sleep(3 * time.Second)
	closeIDs, err := r.svc.Recheck(context.Background(), []string{opened.SessionID})
	if err != nil || len(closeIDs) != 1 {
		t.Fatalf("after expiry: %v %v", closeIDs, err)
	}
}

// No coalescing: 1000 identical opens are 1000 decisions and 1000 rows.
func TestLive_AThousandIdenticalOpensAreAThousandSessions(t *testing.T) {
	cfg := roomy()
	cfg.Limits.PerKey, cfg.Limits.PerUser, cfg.Limits.PerProject = 2000, 2000, 2000
	r := newLiveRig(t, cfg)
	const opens = 1000
	var wg sync.WaitGroup
	sem := make(chan struct{}, 20)
	for range opens {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			if got := r.open(); !got.Allow {
				t.Errorf("refused: %+v", got)
			}
		})
	}
	wg.Wait()
	var rows, distinct int
	if err := r.platform.DB().QueryRow(`SELECT count(*), count(DISTINCT id) FROM ssh_tunnel_sessions WHERE key_id = $1`, keyX).Scan(&rows, &distinct); err != nil {
		t.Fatal(err)
	}
	if rows != opens || distinct != opens {
		t.Fatalf("rows %d, distinct %d, want %d", rows, distinct, opens)
	}
}

// The shared counter holds the per-user limit across replicas: two services over one database.
func TestLive_ThePerUserLimitIsSharedAcrossReplicas(t *testing.T) {
	cfg := roomy()
	cfg.Limits.PerUser = 3
	r := newLiveRig(t, cfg)
	facts := NewPostgresFacts(r.platform.DB(), r.platform, r.platform, r.platform, r.platform)
	authorizer, err := service.NewSSHAuthorizer(facts, NewBanList(r.platform), "db.example.test")
	must(t, err)
	authorizer.WithPolicy(enforce.New(enforce.Options{Directory: r.platform, Grants: r.platform}))
	other, err := NewService(authorizer, facts, ratelimit.NewPostgres(r.platform.DB()), NewPostgresStore(r.platform.DB()), newGuard(t, NewPostgresEdgeStore(r.platform.DB())), cfg)
	must(t, err)
	r.open()
	r.open()
	req := service.SSHAuthorizeRequest{KeyID: keyX, Host: projectP, Port: domain.SSHPortPostgres, ClientIP: clientAddr}
	if got := other.Open(context.Background(), req); !got.Allow {
		t.Fatalf("third open on the other replica: %+v", got)
	}
	if got := other.Open(context.Background(), req); got.Allow || got.Reason != domain.SSHDenyRateLimited {
		t.Fatalf("fourth: %+v", got)
	}
}
