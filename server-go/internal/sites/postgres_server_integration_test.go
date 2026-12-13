//go:build integration

package sites_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/sites"
	"github.com/excalibase/provisioning-poc/internal/testutil/sitestest"
)

// Server sites (EXC-661) against the real platform database, which also proves migration 000090 applies.

type serverSitesHarness struct {
	service   *sites.Service
	store     *sites.PostgresStore
	publisher *sitestest.Publisher
	project   string
}

func newPostgresServerSites(t *testing.T, project string) *serverSitesHarness {
	t.Helper()
	store := sites.NewPostgresStore(platformDB(t).DB())
	publisher := sitestest.NewPublisher()
	service, err := sites.NewService(store, publisher, sitestest.NewOrigins(), sites.Options{BaseDomain: "example.app", SpoolDir: t.TempDir(),
		Flags: features.NewStatic(features.SitesServer), Code: store, OutboundWorker: "excalibase-sites-outbound",
		Outbound: &sitestest.Outbound{Worker: "excalibase-sites-outbound"}})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	// Each deploy a second after the last, so "newest" is never a tie.
	var mu sync.Mutex
	clock := time.Now().UTC().Truncate(time.Microsecond)
	service.SetNow(func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		clock = clock.Add(time.Second)
		return clock
	})
	return &serverSitesHarness{service: service, store: store, publisher: publisher, project: project}
}

func (h *serverSitesHarness) deploy(t *testing.T, site *sites.Site, worker string) (*sites.Deploy, error) {
	t.Helper()
	return h.service.Deploy(context.Background(), sites.DeployRequest{ProjectID: h.project, SiteID: site.ID, Actor: "dev",
		Body: bytes.NewReader(sitestest.ServerDist(t, worker))})
}

func (h *serverSitesHarness) keptCode(t *testing.T, siteID string) int {
	t.Helper()
	var kept int
	if err := platformDB(t).DB().QueryRow(`SELECT count(*) FROM site_deploy_code WHERE site_id = $1`, siteID).Scan(&kept); err != nil {
		t.Fatalf("count kept code: %v", err)
	}
	return kept
}

func TestPostgresServerSiteDeploysRollsBackAndKeepsItsCode(t *testing.T) {
	ensureProjects(t, "proj-other", "proj-server-a")
	h := newPostgresServerSites(t, "proj-server-a")
	ctx := context.Background()
	site, err := h.service.CreateKind(ctx, h.project, "server-shop", sites.KindServer, nil, "dev")
	if err != nil {
		t.Fatalf("CreateKind: %v", err)
	}
	first, err := h.deploy(t, site, "export default 'v1'")
	if err != nil {
		t.Fatalf("first deploy: %v", err)
	}
	if _, err := h.deploy(t, site, "export default 'v2'"); err != nil {
		t.Fatalf("second deploy: %v", err)
	}
	read, err := h.store.GetDeploy(ctx, h.project, site.ID, first.ID)
	if err != nil || read.Kind != sites.KindServer || read.Server == nil || read.Server.Main != "worker.js" ||
		read.Server.CompatibilityDate != "2025-09-01" || read.Server.Modules != 2 {
		t.Fatalf("read = %+v err=%v", read, err)
	}
	if _, err := h.service.Rollback(ctx, h.project, site.ID, first.ID); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if body := h.publisher.ModuleBodies[sites.ScriptName(site)]["worker.js"]; body != "export default 'v1'" {
		t.Fatalf("worker.js after rollback = %q", body)
	}
	if _, err := h.store.GetCode(ctx, "proj-other", site.ID, first.ID); !errors.Is(err, sites.ErrServerCodeGone) {
		t.Fatalf("another project read the code: err=%v", err)
	}
}

func TestPostgresServerCodeIsPrunedToTheWindowAndTheLiveDeploy(t *testing.T) {
	ensureProjects(t, "proj-server-b")
	h := newPostgresServerSites(t, "proj-server-b")
	ctx := context.Background()
	site, err := h.service.CreateKind(ctx, h.project, "server-prune", sites.KindServer, nil, "dev")
	if err != nil {
		t.Fatalf("CreateKind: %v", err)
	}
	oldest, err := h.deploy(t, site, "export default 0")
	if err != nil {
		t.Fatalf("deploy: %v", err)
	}
	for i := range sites.ServerCodeKept {
		if _, err := h.deploy(t, site, "export default "+string(rune('a'+i))); err != nil {
			t.Fatalf("deploy %d: %v", i, err)
		}
	}
	if kept := h.keptCode(t, site.ID); kept != sites.ServerCodeKept {
		t.Fatalf("kept = %d, want %d", kept, sites.ServerCodeKept)
	}
	if _, err := h.service.Rollback(ctx, h.project, site.ID, oldest.ID); !errors.Is(err, sites.ErrServerCodeGone) {
		t.Fatalf("rollback past the window: err=%v", err)
	}
	// A failed publish keeps the live deploy and its code, and keeps none of its own.
	h.publisher.FailPut = errors.New("cloudflare answered 500")
	if _, err := h.deploy(t, site, "export default 'broken'"); err == nil {
		t.Fatal("want the publish to fail")
	}
	if kept := h.keptCode(t, site.ID); kept != sites.ServerCodeKept {
		t.Fatalf("kept after a failed deploy = %d, want %d", kept, sites.ServerCodeKept)
	}
	stored, _ := h.store.Get(ctx, h.project, site.ID)
	if _, err := h.store.GetCode(ctx, h.project, site.ID, stored.LiveDeployID); err != nil {
		t.Fatalf("the live deploy's code: %v", err)
	}
	h.publisher.FailPut = nil
	if err := h.service.Delete(ctx, h.project, site.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if kept := h.keptCode(t, site.ID); kept != 0 {
		t.Fatalf("kept after the site was deleted = %d", kept)
	}
}

func TestPostgresServerSitesCountAgainstTheirOwnLimit(t *testing.T) {
	ensureProjects(t, "proj-kind")
	store := sites.NewPostgresStore(platformDB(t).DB())
	ctx := context.Background()
	server := newSite("kind-1", "proj-kind", "kind-ssr")
	server.Kind = sites.KindServer
	if err := store.Create(ctx, server, 5, 1); err != nil {
		t.Fatalf("create: %v", err)
	}
	second := newSite("kind-2", "proj-kind", "kind-ssr-two")
	second.Kind = sites.KindServer
	if err := store.Create(ctx, second, 5, 1); !errors.Is(err, sites.ErrServerSiteLimitReached) {
		t.Fatalf("err = %v, want the server site limit", err)
	}
	if err := store.Create(ctx, newSite("kind-3", "proj-kind", "kind-static"), 5, 1); err != nil {
		t.Fatalf("a static site beside it: %v", err)
	}
	read, err := store.Get(ctx, "proj-kind", "kind-3")
	if err != nil || read.Kind != sites.KindStatic {
		t.Fatalf("read = %+v err=%v", read, err)
	}
}

func TestPostgresServerCodeKeepsToTheSitesByteBudget(t *testing.T) {
	ensureProjects(t, "proj-server-c")
	h := newPostgresServerSites(t, "proj-server-c")
	ctx := context.Background()
	site, err := h.service.CreateKind(ctx, h.project, "server-budget", sites.KindServer, nil, "dev")
	if err != nil {
		t.Fatalf("CreateKind: %v", err)
	}
	var deploys []*sites.Deploy
	for i := range 3 {
		deploy, err := h.deploy(t, site, "export default "+string(rune('a'+i)))
		if err != nil {
			t.Fatalf("deploy %d: %v", i, err)
		}
		deploys = append(deploys, deploy)
	}
	var newest int64
	if err := platformDB(t).DB().QueryRow(`SELECT octet_length(packed) FROM site_deploy_code WHERE deploy_id = $1`, deploys[2].ID).Scan(&newest); err != nil {
		t.Fatalf("size: %v", err)
	}
	// A budget that holds only the newest: the two before it go, the live one (the newest) stays.
	if err := h.store.PruneCode(ctx, h.project, site.ID, sites.CodeRetention{Keep: sites.ServerCodeKept, MaxBytes: newest, PendingSince: time.Now()}); err != nil {
		t.Fatalf("PruneCode: %v", err)
	}
	if kept := h.keptCode(t, site.ID); kept != 1 {
		t.Fatalf("kept = %d, want only the newest", kept)
	}
	listed, err := h.store.ListServerSites(ctx)
	if err != nil {
		t.Fatalf("ListServerSites: %v", err)
	}
	found := false
	for _, server := range listed {
		found = found || server.ID == site.ID
		if server.Kind != sites.KindServer {
			t.Fatalf("listed a %s site", server.Kind)
		}
	}
	if !found {
		t.Fatal("the server site is not listed")
	}
}

func TestPostgresServerCodeCloudflareRunsOutlivesLaterFailures(t *testing.T) {
	ensureProjects(t, "proj-server-d")
	h := newPostgresServerSites(t, "proj-server-d")
	ctx := context.Background()
	site, err := h.service.CreateKind(ctx, h.project, "server-running", sites.KindServer, nil, "dev")
	if err != nil {
		t.Fatalf("CreateKind: %v", err)
	}
	if _, err := h.deploy(t, site, "export default 'live'"); err != nil {
		t.Fatalf("first: %v", err)
	}
	h.publisher.FailKV = errors.New("kv down")
	if _, err := h.deploy(t, site, "export default 'running'"); err == nil {
		t.Fatal("want the route write to fail")
	}
	h.publisher.FailKV = nil
	h.publisher.FailSession = errors.New("cloudflare answered 500")
	if _, err := h.deploy(t, site, "export default 'never'"); err == nil {
		t.Fatal("want the upload session to fail")
	}
	var running string
	if err := platformDB(t).DB().QueryRow(`SELECT id FROM site_deploys WHERE site_id = $1 AND published_at IS NOT NULL
		ORDER BY published_at DESC LIMIT 1`, site.ID).Scan(&running); err != nil {
		t.Fatalf("published deploy: %v", err)
	}
	if _, err := h.store.GetCode(ctx, h.project, site.ID, running); err != nil {
		t.Fatalf("the code Cloudflare runs was pruned: %v", err)
	}
	// A pending deploy older than any lease keeps nothing.
	stale := &sites.Deploy{ID: "00000000-0000-4000-8000-0000000000d1", SiteID: site.ID, ProjectID: h.project, Kind: sites.KindServer,
		Status: sites.DeployPending, CreatedAt: time.Now().Add(-2 * sites.MaxDeployDuration)}
	if err := h.store.CreateDeploy(ctx, stale); err != nil {
		t.Fatalf("CreateDeploy: %v", err)
	}
	if err := h.store.PutCode(ctx, stale, []byte("x")); err != nil {
		t.Fatalf("PutCode: %v", err)
	}
	if err := h.store.PruneCode(ctx, h.project, site.ID, sites.CodeRetention{Keep: sites.ServerCodeKept, MaxBytes: 1 << 30,
		PendingSince: time.Now().Add(-sites.MaxDeployDuration)}); err != nil {
		t.Fatalf("PruneCode: %v", err)
	}
	if _, err := h.store.GetCode(ctx, h.project, site.ID, stale.ID); !errors.Is(err, sites.ErrServerCodeGone) {
		t.Fatalf("stale pending code: err=%v", err)
	}
}

// Migration 000109: a site's variables are kept, snapshotted with a deploy and gone with the site.
func TestPostgresRuntimeVariablesAreSnapshottedWithTheDeploy(t *testing.T) {
	ensureProjects(t, "proj-other", "proj-server-vars")
	h := newPostgresServerSites(t, "proj-server-vars")
	ctx := context.Background()
	site, err := h.service.CreateKind(ctx, h.project, "server-vars", sites.KindServer, nil, "dev")
	if err != nil {
		t.Fatalf("CreateKind: %v", err)
	}
	if err := h.service.SetRuntimeVars(ctx, h.project, site.ID, map[string]string{"MODE": "one"}); err != nil {
		t.Fatalf("SetRuntimeVars: %v", err)
	}
	deploy, err := h.deploy(t, site, "export default 1")
	if err != nil {
		t.Fatalf("deploy: %v", err)
	}
	if err := h.service.SetRuntimeVars(ctx, h.project, site.ID, map[string]string{"MODE": "two"}); err != nil {
		t.Fatalf("SetRuntimeVars again: %v", err)
	}
	read, err := h.store.GetDeploy(ctx, h.project, site.ID, deploy.ID)
	if err != nil || read.Server == nil || read.Server.RuntimeVars["MODE"] != "one" {
		t.Fatalf("snapshot = %+v err=%v", read, err)
	}
	if vars, err := h.store.RuntimeVars(ctx, "proj-other", site.ID); !errors.Is(err, sites.ErrSiteNotFound) {
		t.Fatalf("another project read %v, err=%v", vars, err)
	}
	if err := h.service.Delete(ctx, h.project, site.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	var left int
	if err := platformDB(t).DB().QueryRow(`SELECT count(*) FROM site_runtime_vars WHERE site_id = $1`, site.ID).Scan(&left); err != nil || left != 0 {
		t.Fatalf("variables left after the site: %d err=%v", left, err)
	}
}

// Migration 000110: the server-visible list is per project and replaced whole.
func TestPostgresServerVisibleSecretsAreReplacedWhole(t *testing.T) {
	ensureProjects(t, "proj-secrets-a", "proj-secrets-b")
	store := sites.NewPostgresStore(platformDB(t).DB())
	ctx := context.Background()
	for _, names := range [][]string{{"A", "B"}, {"B", "C"}, {}} {
		if err := store.SetServerVisibleSecrets(ctx, "proj-secrets-a", names, "dev"); err != nil {
			t.Fatalf("set %v: %v", names, err)
		}
		got, err := store.ServerVisibleSecrets(ctx, "proj-secrets-a")
		if err != nil || len(got) != len(names) {
			t.Fatalf("after %v: %v err=%v", names, got, err)
		}
	}
	// Project A is left non-empty, so a write for B that forgot its project filter would change it.
	if err := store.SetServerVisibleSecrets(ctx, "proj-secrets-a", []string{"KEEP1", "KEEP2"}, "dev"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetServerVisibleSecrets(ctx, "proj-secrets-b", []string{"X"}, "dev"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetServerVisibleSecrets(ctx, "proj-secrets-b", []string{"Y"}, "dev"); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.ServerVisibleSecrets(ctx, "proj-secrets-a"); len(got) != 2 || got[0] != "KEEP1" || got[1] != "KEEP2" {
		t.Fatalf("project A changed when B was written: %v", got)
	}
	if got, _ := store.ServerVisibleSecrets(ctx, "proj-secrets-b"); len(got) != 1 || got[0] != "Y" {
		t.Fatalf("project B = %v", got)
	}
}

// One variable at a time, in one statement: concurrent writers on different names all keep their change,
// the limit holds, a variable is removed alone, and another project's id changes nothing.
func TestPostgresPerVariableWritesKeepTheOthers(t *testing.T) {
	ensureProjects(t, "proj-other", "proj-per-var")
	h := newPostgresServerSites(t, "proj-per-var")
	ctx := context.Background()
	site, err := h.service.CreateKind(ctx, h.project, "per-var", sites.KindServer, nil, "dev")
	if err != nil {
		t.Fatalf("CreateKind: %v", err)
	}
	setConcurrently(t, h, site.ID, 20)
	if vars, err := h.service.RuntimeVars(ctx, h.project, site.ID); err != nil || len(vars) != 20 {
		t.Fatalf("after 20 concurrent writers: %d variables, err=%v", len(vars), err)
	}
	if err := h.service.SetRuntimeVar(ctx, h.project, site.ID, "V3", "again"); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if err := h.service.DeleteRuntimeVar(ctx, h.project, site.ID, "V4"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	vars, _ := h.service.RuntimeVars(ctx, h.project, site.ID)
	if len(vars) != 19 || vars["V3"] != "again" || vars["V4"] != "" {
		t.Fatalf("vars = %v", vars)
	}
	assertOtherProjectChangesNothing(t, h, site.ID)
	assertLimitHolds(t, h, site.ID)
}

func setConcurrently(t *testing.T, h *serverSitesHarness, siteID string, count int) {
	t.Helper()
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := h.service.SetRuntimeVar(context.Background(), h.project, siteID, fmt.Sprintf("V%d", i), "x"); err != nil {
				t.Errorf("set V%d: %v", i, err)
			}
		}(i)
	}
	wg.Wait()
}

func assertOtherProjectChangesNothing(t *testing.T, h *serverSitesHarness, siteID string) {
	t.Helper()
	ctx := context.Background()
	if err := h.store.SetRuntimeVar(ctx, "proj-other", siteID, "STOLEN", "x", 64); !errors.Is(err, sites.ErrSiteNotFound) {
		t.Fatalf("another project set a variable: err=%v", err)
	}
	if err := h.store.DeleteRuntimeVar(ctx, "proj-other", siteID, "V3"); err != nil {
		t.Fatalf("delete from another project: %v", err)
	}
	if vars, _ := h.service.RuntimeVars(ctx, h.project, siteID); vars["V3"] != "again" {
		t.Fatalf("another project removed a variable: %v", vars)
	}
}

func assertLimitHolds(t *testing.T, h *serverSitesHarness, siteID string) {
	t.Helper()
	ctx := context.Background()
	for i := 20; i < 65; i++ {
		if err := h.service.SetRuntimeVar(ctx, h.project, siteID, fmt.Sprintf("V%d", i), "x"); err != nil {
			t.Fatalf("set V%d: %v", i, err)
		}
	}
	if err := h.service.SetRuntimeVar(ctx, h.project, siteID, "ONE_MORE", "x"); err == nil {
		t.Fatal("a 65th variable was kept")
	}
	if err := h.service.SetRuntimeVar(ctx, h.project, siteID, "V5", "changed"); err != nil {
		t.Fatalf("replacing at the limit: %v", err)
	}
}
