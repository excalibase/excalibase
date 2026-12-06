//go:build integration

package apphost_test

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

func sampleDeploy(projectID, appID, createdBy string) *apphost.Deploy {
	value := "production"
	return &apphost.Deploy{
		ID:        appID + "-deploy-" + createdBy,
		AppID:     appID,
		ProjectID: projectID,
		Image:     "ghcr.io/acme/storefront:1.4.2",
		Spec: apphost.DeploySpec{
			Image: "ghcr.io/acme/storefront:1.4.2",
			Env:   []apphost.EnvSummary{{Name: "MODE", Kind: apphost.KindLiteral}},
			Port:  8080, Replicas: 1,
			Resources: apphost.DeployResources{
				CPURequest: "250m", CPULimit: "1", MemoryRequest: "512Mi", MemoryLimit: "1Gi",
			},
		},
		Config: apphost.DeployConfig{
			Image: "ghcr.io/acme/storefront:1.4.2",
			Env:   []apphost.EnvVar{{Name: "MODE", Kind: apphost.KindLiteral, Value: &value}},
			Port:  8080, Replicas: 1, Tier: domain.Standard,
		},
		Status:    apphost.DeployStatusPending,
		CreatedBy: createdBy,
		CreatedAt: time.Now().UTC(),
	}
}

func TestPGDeployStore_CreateAssignsRevision(t *testing.T) {
	ensureProjects(t, "proj_deploy_rt")
	appStore := newPGAppStore(t)
	deployStore := apphost.NewPostgresDeployStore(sharedDB)

	app := sampleApp("proj_deploy_rt", "app_deploy_rt", "storefront")
	if err := appStore.Create(app, 1); err != nil {
		t.Fatalf("create app: %v", err)
	}

	first := sampleDeploy(app.ProjectID, app.ID, "dev-1")
	if err := deployStore.Create(first); err != nil {
		t.Fatalf("create first deploy: %v", err)
	}
	if first.Revision != 1 {
		t.Errorf("first revision: got %d want 1", first.Revision)
	}
	if err := deployStore.UpdateStatus(first.ID, apphost.DeployStatusSucceeded, "", timePtr(time.Now())); err != nil {
		t.Fatalf("update status: %v", err)
	}

	second := sampleDeploy(app.ProjectID, app.ID, "dev-2")
	if err := deployStore.Create(second); err != nil {
		t.Fatalf("create second deploy: %v", err)
	}
	if second.Revision != 2 {
		t.Errorf("second revision: got %d want 2", second.Revision)
	}

	latest, err := deployStore.GetLatest(app.ProjectID, app.ID)
	if err != nil {
		t.Fatalf("get latest: %v", err)
	}
	if latest == nil || latest.Revision != 2 {
		t.Fatalf("latest: got %+v", latest)
	}

	all, err := deployStore.ListByApp(app.ProjectID, app.ID, 0)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(all) != 2 || all[0].Revision != 2 || all[1].Revision != 1 {
		t.Fatalf("list order: got %+v", all)
	}
}

func TestPGDeployStore_CreateSupersedesEarlierPendingOrRolling(t *testing.T) {
	ensureProjects(t, "proj_deploy_supersede")
	appStore := newPGAppStore(t)
	deployStore := apphost.NewPostgresDeployStore(sharedDB)

	app := sampleApp("proj_deploy_supersede", "app_deploy_supersede", "storefront")
	if err := appStore.Create(app, 1); err != nil {
		t.Fatalf("create app: %v", err)
	}

	first := sampleDeploy(app.ProjectID, app.ID, "dev-1")
	if err := deployStore.Create(first); err != nil {
		t.Fatalf("create first deploy: %v", err)
	}

	second := sampleDeploy(app.ProjectID, app.ID, "dev-2")
	if err := deployStore.Create(second); err != nil {
		t.Fatalf("create second deploy: %v", err)
	}

	all, err := deployStore.ListByApp(app.ProjectID, app.ID, 0)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("expected 2 deploys, got %d", len(all))
	}
	if all[0].ID != second.ID || all[0].Status != apphost.DeployStatusPending {
		t.Errorf("second deploy: got %+v", all[0])
	}
	if all[1].ID != first.ID || all[1].Status != apphost.DeployStatusSuperseded {
		t.Errorf("first deploy should be superseded: got %+v", all[1])
	}

	if err := deployStore.UpdateStatus(first.ID, apphost.DeployStatusSucceeded, "", timePtr(time.Now())); err != nil {
		t.Fatalf("update status: %v", err)
	}
	stillSuperseded, err := deployStore.ListByApp(app.ProjectID, app.ID, 0)
	if err != nil {
		t.Fatalf("list after late write: %v", err)
	}
	if stillSuperseded[1].Status != apphost.DeployStatusSuperseded {
		t.Errorf("first deploy after its late write: got %q, want it to stay superseded", stillSuperseded[1].Status)
	}
}

func TestPGDeployStore_GetLatest_NoDeploysIsNil(t *testing.T) {
	ensureProjects(t, "proj_deploy_empty")
	appStore := newPGAppStore(t)
	deployStore := apphost.NewPostgresDeployStore(sharedDB)

	app := sampleApp("proj_deploy_empty", "app_deploy_empty", "storefront")
	if err := appStore.Create(app, 1); err != nil {
		t.Fatalf("create app: %v", err)
	}

	latest, err := deployStore.GetLatest(app.ProjectID, app.ID)
	if err != nil {
		t.Fatalf("get latest: %v", err)
	}
	if latest != nil {
		t.Fatalf("expected nil for an app with no deploys, got %+v", latest)
	}
}

func TestPGDeployStore_GetLatest_InvalidIDsError(t *testing.T) {
	deployStore := apphost.NewPostgresDeployStore(sharedDB)
	if _, err := deployStore.GetLatest("bad id", "app1"); err == nil {
		t.Fatal("expected an error for an invalid project id")
	}
	if _, err := deployStore.GetLatest("proj1", "bad id"); err == nil {
		t.Fatal("expected an error for an invalid app id")
	}
}

func TestPGDeployStore_UpdateStatus_UnknownIDIsNoop(t *testing.T) {
	deployStore := apphost.NewPostgresDeployStore(sharedDB)
	if err := deployStore.UpdateStatus("does-not-exist", apphost.DeployStatusSucceeded, "", timePtr(time.Now())); err != nil {
		t.Fatalf("update status on an unknown id must not error, got %v", err)
	}
}

func TestPGDeployStore_Create_RejectsNonPendingStatus(t *testing.T) {
	ensureProjects(t, "proj_deploy_badstatus")
	appStore := newPGAppStore(t)
	deployStore := apphost.NewPostgresDeployStore(sharedDB)

	app := sampleApp("proj_deploy_badstatus", "app_deploy_badstatus", "storefront")
	if err := appStore.Create(app, 1); err != nil {
		t.Fatalf("create app: %v", err)
	}

	deploy := sampleDeploy(app.ProjectID, app.ID, "dev-1")
	deploy.Status = apphost.DeployStatusRolling
	if err := deployStore.Create(deploy); err == nil {
		t.Fatal("expected an error creating a deploy that is not pending")
	}
}

func TestPGDeployStore_ConfigAndRedeployOfRoundTrip(t *testing.T) {
	ensureProjects(t, "proj_deploy_config")
	appStore := newPGAppStore(t)
	deployStore := apphost.NewPostgresDeployStore(sharedDB)

	app := sampleApp("proj_deploy_config", "app_deploy_config", "storefront")
	if err := appStore.Create(app, 1); err != nil {
		t.Fatalf("create app: %v", err)
	}

	source := sampleDeploy(app.ProjectID, app.ID, "dev-1")
	if err := deployStore.Create(source); err != nil {
		t.Fatalf("create source deploy: %v", err)
	}

	redeploy := sampleDeploy(app.ProjectID, app.ID, "dev-2")
	redeploy.RedeployOf = source.ID
	if err := deployStore.Create(redeploy); err != nil {
		t.Fatalf("create redeploy: %v", err)
	}

	got, err := deployStore.Get(app.ProjectID, app.ID, redeploy.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got == nil {
		t.Fatal("expected the redeploy row")
	}
	if got.RedeployOf != source.ID {
		t.Errorf("redeployOf: got %q want %q", got.RedeployOf, source.ID)
	}
	if len(got.Config.Env) != 1 || got.Config.Env[0].Value == nil || *got.Config.Env[0].Value != "production" {
		t.Errorf("config env did not round-trip: got %+v", got.Config.Env)
	}
	if got.Config.Tier != domain.Standard {
		t.Errorf("config tier: got %q want %q", got.Config.Tier, domain.Standard)
	}

	sourceGot, err := deployStore.Get(app.ProjectID, app.ID, source.ID)
	if err != nil {
		t.Fatalf("get source: %v", err)
	}
	if sourceGot == nil || sourceGot.RedeployOf != "" {
		t.Fatalf("a plain deploy must have no redeployOf: got %+v", sourceGot)
	}
}

func TestPGDeployStore_Get_CrossAppAndCrossProjectAreNotFound(t *testing.T) {
	ensureProjects(t, "proj_deploy_get_a", "proj_deploy_get_b")
	appStore := newPGAppStore(t)
	deployStore := apphost.NewPostgresDeployStore(sharedDB)

	appA := sampleApp("proj_deploy_get_a", "app_deploy_get_a", "storefront")
	if err := appStore.Create(appA, 1); err != nil {
		t.Fatalf("create app a: %v", err)
	}
	appB := sampleApp("proj_deploy_get_b", "app_deploy_get_b", "storefront")
	if err := appStore.Create(appB, 1); err != nil {
		t.Fatalf("create app b: %v", err)
	}

	deploy := sampleDeploy(appA.ProjectID, appA.ID, "dev-1")
	if err := deployStore.Create(deploy); err != nil {
		t.Fatalf("create deploy: %v", err)
	}

	if got, err := deployStore.Get(appB.ProjectID, appA.ID, deploy.ID); err != nil || got != nil {
		t.Errorf("cross-project get: got %+v, %v", got, err)
	}
	if got, err := deployStore.Get(appA.ProjectID, appB.ID, deploy.ID); err != nil || got != nil {
		t.Errorf("cross-app get: got %+v, %v", got, err)
	}
	if got, err := deployStore.Get(appA.ProjectID, appA.ID, "does-not-exist"); err != nil || got != nil {
		t.Errorf("unknown id get: got %+v, %v", got, err)
	}
}

func TestPGDeployStore_Get_InvalidIDsError(t *testing.T) {
	deployStore := apphost.NewPostgresDeployStore(sharedDB)
	if _, err := deployStore.Get("bad id", "app1", "dep1"); err == nil {
		t.Fatal("expected an error for an invalid project id")
	}
	if _, err := deployStore.Get("proj1", "bad id", "dep1"); err == nil {
		t.Fatal("expected an error for an invalid app id")
	}
}

func TestPGDeployStore_ClosedDBErrors(t *testing.T) {
	db, err := sql.Open("postgres", "postgres://x:x@127.0.0.1:1/x?sslmode=disable")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	db.Close()
	deployStore := apphost.NewPostgresDeployStore(db)

	if err := deployStore.Create(sampleDeploy("proj1", "app1", "dev-1")); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Errorf("Create on a closed db: got %v", err)
	}
	if err := deployStore.UpdateStatus("dep1", apphost.DeployStatusSucceeded, "", nil); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Errorf("UpdateStatus on a closed db: got %v", err)
	}
	if _, err := deployStore.ListByApp("proj1", "app1", 0); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Errorf("ListByApp on a closed db: got %v", err)
	}
	if _, err := deployStore.Get("proj1", "app1", "dep1"); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Errorf("Get on a closed db: got %v", err)
	}
}

func timePtr(t time.Time) *time.Time { return &t }

// A finished deploy and the app's status land together, and the status is
// observed state: it moves no version a developer's edit is checked against.
func TestPGDeployStore_FinishSetsTheAppStatus(t *testing.T) {
	ensureProjects(t, "proj_deploy_finish")
	appStore := newPGAppStore(t)
	deployStore := apphost.NewPostgresDeployStore(sharedDB)
	app := sampleApp("proj_deploy_finish", "app_deploy_finish", "storefront")
	if err := appStore.Create(app, 1); err != nil {
		t.Fatalf("create app: %v", err)
	}
	deploy := sampleDeploy(app.ProjectID, app.ID, "dev-1")
	if err := deployStore.Create(deploy); err != nil {
		t.Fatalf("create deploy: %v", err)
	}

	if err := deployStore.Finish(deploy.ID, apphost.DeployStatusSucceeded, "", time.Now(), apphost.StatusRunning); err != nil {
		t.Fatalf("finish: %v", err)
	}
	got, err := appStore.Get(app.ProjectID, app.ID)
	if err != nil {
		t.Fatalf("get app: %v", err)
	}
	if got.Status != apphost.StatusRunning {
		t.Errorf("app status: got %q want %q", got.Status, apphost.StatusRunning)
	}
	if got.Version != app.Version {
		t.Errorf("an observed status must not move the version: got %d want %d", got.Version, app.Version)
	}
	var column string
	if err := sharedDB.QueryRow(`SELECT status FROM apps WHERE project_id = $1 AND id = $2`, app.ProjectID, app.ID).
		Scan(&column); err != nil || column != apphost.StatusRunning {
		t.Errorf("status column: got %q (%v) want %q", column, err, apphost.StatusRunning)
	}
	stored, _ := deployStore.Get(app.ProjectID, app.ID, deploy.ID)
	if stored.Status != apphost.DeployStatusSucceeded || stored.FinishedAt == nil {
		t.Errorf("deploy: got %+v", stored)
	}
}

// A superseded deploy finishing late must not speak for the app.
func TestPGDeployStore_FinishOfASupersededDeployLeavesTheApp(t *testing.T) {
	ensureProjects(t, "proj_deploy_late")
	appStore := newPGAppStore(t)
	deployStore := apphost.NewPostgresDeployStore(sharedDB)
	app := sampleApp("proj_deploy_late", "app_deploy_late", "storefront")
	if err := appStore.Create(app, 1); err != nil {
		t.Fatalf("create app: %v", err)
	}
	first := sampleDeploy(app.ProjectID, app.ID, "dev-1")
	second := sampleDeploy(app.ProjectID, app.ID, "dev-2")
	for _, deploy := range []*apphost.Deploy{first, second} {
		if err := deployStore.Create(deploy); err != nil {
			t.Fatalf("create deploy: %v", err)
		}
	}

	if err := deployStore.Finish(first.ID, apphost.DeployStatusFailed, "boom", time.Now(), apphost.StatusFailed); err != nil {
		t.Fatalf("finish: %v", err)
	}
	got, _ := appStore.Get(app.ProjectID, app.ID)
	if got.Status != apphost.StatusCreated {
		t.Errorf("app status: got %q, want it untouched", got.Status)
	}
	stored, _ := deployStore.Get(app.ProjectID, app.ID, first.ID)
	if stored.Status != apphost.DeployStatusSuperseded {
		t.Errorf("first deploy: got %q want superseded", stored.Status)
	}
}

// A failure whose effect on serving could not be observed leaves the app as it was.
func TestPGDeployStore_FinishWithNoAppStatusLeavesTheApp(t *testing.T) {
	ensureProjects(t, "proj_deploy_unobserved")
	appStore := newPGAppStore(t)
	deployStore := apphost.NewPostgresDeployStore(sharedDB)
	app := sampleApp("proj_deploy_unobserved", "app_deploy_unobserved", "storefront")
	if err := appStore.Create(app, 1); err != nil {
		t.Fatalf("create app: %v", err)
	}
	deploy := sampleDeploy(app.ProjectID, app.ID, "dev-1")
	if err := deployStore.Create(deploy); err != nil {
		t.Fatalf("create deploy: %v", err)
	}
	if err := deployStore.Finish(deploy.ID, apphost.DeployStatusFailed, "boom", time.Now(), ""); err != nil {
		t.Fatalf("finish: %v", err)
	}
	got, _ := appStore.Get(app.ProjectID, app.ID)
	if got.Status != apphost.StatusCreated {
		t.Errorf("app status: got %q, want it untouched", got.Status)
	}
	stored, _ := deployStore.Get(app.ProjectID, app.ID, deploy.ID)
	if stored.Status != apphost.DeployStatusFailed {
		t.Errorf("deploy: got %q want failed", stored.Status)
	}
}

func TestPGDeployStore_FinishRefusesAnUnknownAppStatus(t *testing.T) {
	deployStore := apphost.NewPostgresDeployStore(sharedDB)
	if err := deployStore.Finish("dep1", apphost.DeployStatusSucceeded, "", time.Now(), "RUNNING"); err == nil {
		t.Fatal("an app status outside the vocabulary must be refused")
	}
}

func TestPGDeployStore_ListUnfinished(t *testing.T) {
	ensureProjects(t, "proj_deploy_unfinished")
	appStore := newPGAppStore(t)
	deployStore := apphost.NewPostgresDeployStore(sharedDB)
	app := sampleApp("proj_deploy_unfinished", "app_deploy_unfinished", "storefront")
	if err := appStore.Create(app, 1); err != nil {
		t.Fatalf("create app: %v", err)
	}
	done := sampleDeploy(app.ProjectID, app.ID, "dev-1")
	if err := deployStore.Create(done); err != nil {
		t.Fatalf("create deploy: %v", err)
	}
	if err := deployStore.Finish(done.ID, apphost.DeployStatusSucceeded, "", time.Now(), apphost.StatusRunning); err != nil {
		t.Fatalf("finish: %v", err)
	}
	rolling := sampleDeploy(app.ProjectID, app.ID, "dev-2")
	if err := deployStore.Create(rolling); err != nil {
		t.Fatalf("create deploy: %v", err)
	}
	if err := deployStore.UpdateStatus(rolling.ID, apphost.DeployStatusRolling, "", nil); err != nil {
		t.Fatalf("roll: %v", err)
	}

	unfinished, err := deployStore.ListUnfinished()
	if err != nil {
		t.Fatalf("list unfinished: %v", err)
	}
	var ours []*apphost.Deploy
	for _, deploy := range unfinished {
		if deploy.AppID == app.ID {
			ours = append(ours, deploy)
		}
	}
	if len(ours) != 1 || ours[0].ID != rolling.ID || ours[0].Config.Image == "" {
		t.Fatalf("unfinished deploys of the app: got %+v, want only the rolling one with its config", ours)
	}
}

func TestPGDeployStore_ClosedDBErrorsOnFinishAndListUnfinished(t *testing.T) {
	db, err := sql.Open("postgres", "postgres://x:x@127.0.0.1:1/x?sslmode=disable")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	db.Close()
	deployStore := apphost.NewPostgresDeployStore(db)
	if err := deployStore.Finish("dep1", apphost.DeployStatusSucceeded, "", time.Now(), apphost.StatusRunning); err == nil {
		t.Error("Finish on a closed db must fail")
	}
	if _, err := deployStore.ListUnfinished(); err == nil {
		t.Error("ListUnfinished on a closed db must fail")
	}
}

func resizeOf(from *apphost.Deploy, tier domain.TierType) *apphost.Deploy {
	resize := *from
	resize.ID = from.ID + "-resize"
	resize.Kind = apphost.DeployKindResize
	resize.Status = apphost.DeployStatusSucceeded
	resize.Config.Tier = tier
	resize.Spec.Resources = apphost.DeployResources{CPURequest: "50m", CPULimit: "250m", MemoryRequest: "128Mi", MemoryLimit: "256Mi"}
	resize.CreatedAt = time.Now().UTC()
	resize.FinishedAt = &resize.CreatedAt
	return &resize
}

// A resized resume is one history entry and the app's recorded size, in one
// write, and only while the app is resuming.
func TestPGDeployStore_RecordResize(t *testing.T) {
	ensureProjects(t, "proj_deploy_resize")
	appStore, app := createdApp(t, "proj_deploy_resize", "app_deploy_resize")
	deployStore := apphost.NewPostgresDeployStore(sharedDB)
	first := sampleDeploy(app.ProjectID, app.ID, "dev-1")
	if err := deployStore.Create(first); err != nil {
		t.Fatalf("create deploy: %v", err)
	}
	if err := deployStore.Finish(first.ID, apphost.DeployStatusSucceeded, "", time.Now(), apphost.StatusRunning); err != nil {
		t.Fatalf("finish: %v", err)
	}

	resize := resizeOf(first, domain.Free)
	if err := deployStore.RecordResize(resize); !errors.Is(err, apphost.ErrAppStatusConflict) {
		t.Fatalf("while running: err = %v, want ErrAppStatusConflict", err)
	}
	if _, err := appStore.Transition(app.ProjectID, app.ID, []string{apphost.StatusRunning}, apphost.StatusResuming); err != nil {
		t.Fatalf("transition: %v", err)
	}
	if err := deployStore.RecordResize(resize); err != nil {
		t.Fatalf("RecordResize: %v", err)
	}

	latest, err := deployStore.GetLatest(app.ProjectID, app.ID)
	if err != nil {
		t.Fatalf("latest: %v", err)
	}
	if latest.ID != resize.ID || latest.Revision != 2 || latest.Kind != apphost.DeployKindResize ||
		latest.Status != apphost.DeployStatusSucceeded || latest.FinishedAt == nil || latest.Config.Tier != domain.Free {
		t.Fatalf("latest = %+v", latest)
	}
	if earlier, _ := deployStore.Get(app.ProjectID, app.ID, first.ID); earlier.Kind != apphost.DeployKindDeploy {
		t.Fatalf("a deploy reads back as kind %q", earlier.Kind)
	}
	stored, err := appStore.Get(app.ProjectID, app.ID)
	if err != nil || stored.Tier != domain.Free || stored.Version != app.Version || stored.Status != apphost.StatusResuming {
		t.Fatalf("app = %+v, %v; the tier moves, the version and status do not", stored, err)
	}

	pending := resizeOf(first, domain.Free)
	pending.ID, pending.Status = "not-finished", apphost.DeployStatusPending
	if err := deployStore.RecordResize(pending); err == nil {
		t.Fatal("a resize is recorded finished, never pending")
	}
}

// A switch back is one write: the finished entry that names the version it went back to, the retired report of
// the entry that stopped, and the app record following the version; all of it or none (EXC-918).
func TestPGDeployStore_RecordSwitch(t *testing.T) {
	ensureProjects(t, "proj_deploy_switch")
	appStore, app := createdApp(t, "proj_deploy_switch", "app_deploy_switch")
	deployStore := apphost.NewPostgresDeployStore(sharedDB)
	first := sampleDeploy(app.ProjectID, app.ID, "dev-1")
	if err := deployStore.Create(first); err != nil {
		t.Fatalf("create deploy: %v", err)
	}
	if err := deployStore.Finish(first.ID, apphost.DeployStatusSucceeded, "", time.Now(), apphost.StatusRunning); err != nil {
		t.Fatalf("finish: %v", err)
	}
	stored, err := appStore.Get(app.ProjectID, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	switched := *first
	switched.ID, switched.RedeployOf, switched.Kind, switched.Status = first.ID+"-switch", first.ID, apphost.DeployKindDeploy, apphost.DeployStatusSucceeded
	switched.CreatedAt, switched.FinishedAt = now, &now
	switched.Spec.Report = &apphost.DeployReport{Strategy: &apphost.StrategyReport{Kind: apphost.StrategyBlueGreen, Phase: apphost.PhaseStandby, SwitchedBackAt: &now}}
	followed := *stored
	followed.Image, followed.ResolvedDigest = "ghcr.io/acme/old@sha256:"+strings.Repeat("ab", 32), "sha256:"+strings.Repeat("ab", 32)
	retired := &apphost.DeployReport{Strategy: &apphost.StrategyReport{Kind: apphost.StrategyBlueGreen, Phase: apphost.PhaseRetired}}
	record := apphost.SwitchRecord{Entry: &switched, RetiredID: first.ID, RetiredReport: retired, App: &followed, ExpectedVersion: stored.Version}

	stale := record
	stale.ExpectedVersion = stored.Version + 5
	if err := deployStore.RecordSwitch(stale); !errors.Is(err, apphost.ErrAppVersionConflict) {
		t.Fatalf("stale version: %v, want ErrAppVersionConflict", err)
	}
	if latest, _ := deployStore.GetLatest(app.ProjectID, app.ID); latest.ID != first.ID {
		t.Fatalf("a refused switch left an entry behind: %+v", latest)
	}
	if err := deployStore.RecordSwitch(record); err != nil {
		t.Fatalf("RecordSwitch: %v", err)
	}
	running, err := deployStore.GetLastSucceeded(app.ProjectID, app.ID)
	if err != nil || running.ID != switched.ID || running.Revision != 2 || running.RedeployOf != first.ID || running.Spec.Report == nil ||
		running.Spec.Report.Strategy.SwitchedBackAt == nil || running.Config.Image != first.Config.Image || running.Kind != apphost.DeployKindDeploy {
		t.Fatalf("what runs = %+v, %v", running, err)
	}
	earlier, _ := deployStore.Get(app.ProjectID, app.ID, first.ID)
	if earlier.Spec.Report == nil || earlier.Spec.Report.Strategy.Phase != apphost.PhaseRetired {
		t.Errorf("the entry that stopped serving: %+v", earlier.Spec.Report)
	}
	after, _ := appStore.Get(app.ProjectID, app.ID)
	if after.Image != followed.Image || after.ResolvedDigest != followed.ResolvedDigest || after.Version != stored.Version+1 {
		t.Errorf("app = image %q digest %q version %d", after.Image, after.ResolvedDigest, after.Version)
	}

	refuseBadSwitches(t, deployStore, appStore, app, &switched, &followed, after.Version)
}

func refuseBadSwitches(t *testing.T, deployStore *apphost.PostgresDeployStore, appStore *apphost.PostgresAppStore, app *apphost.App,
	switched *apphost.Deploy, followed *apphost.App, version int) {
	t.Helper()
	unfinished := *switched
	unfinished.ID, unfinished.Status = "not-finished", apphost.DeployStatusPending
	if err := deployStore.RecordSwitch(apphost.SwitchRecord{Entry: &unfinished, App: followed, ExpectedVersion: version}); err == nil {
		t.Fatal("a switch is recorded finished, never pending")
	}
	unnamed := *switched
	unnamed.ID, unnamed.RedeployOf = "unnamed", ""
	if err := deployStore.RecordSwitch(apphost.SwitchRecord{Entry: &unnamed, App: followed, ExpectedVersion: version}); err == nil {
		t.Fatal("a switch names the version it went back to")
	}
	if _, err := appStore.Transition(app.ProjectID, app.ID, []string{apphost.StatusRunning}, apphost.StatusResuming); err != nil {
		t.Fatalf("resume: %v", err)
	}
	later := *switched
	later.ID = "while-resuming"
	if err := deployStore.RecordSwitch(apphost.SwitchRecord{Entry: &later, App: followed, ExpectedVersion: version}); !errors.Is(err, apphost.ErrAppBusy) {
		t.Fatalf("while resuming: %v, want ErrAppBusy", err)
	}
}

// AdmitSwitch asks the budget and writes nothing (EXC-918).
func TestPGDeployStore_AdmitSwitch(t *testing.T) {
	ensureProjects(t, "proj_deploy_admit")
	appStore, app := createdApp(t, "proj_deploy_admit", "app_deploy_admit")
	deployStore := apphost.NewPostgresDeployStore(sharedDB)
	stored, err := appStore.Get(app.ProjectID, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	followed := *stored
	followed.Image = "ghcr.io/acme/old@sha256:" + strings.Repeat("cd", 32)
	if err := deployStore.AdmitSwitch(&followed); err != nil {
		t.Fatalf("AdmitSwitch: %v", err)
	}
	if after, _ := appStore.Get(app.ProjectID, app.ID); after.Version != stored.Version || after.Image != stored.Image {
		t.Errorf("an admission wrote the app: %+v", after)
	}
	missing := followed
	missing.ID = "app_missing_admit"
	if err := deployStore.AdmitSwitch(&missing); !errors.Is(err, apphost.ErrAppNotFound) {
		t.Errorf("missing app: %v", err)
	}
}

// What an app runs is its newest succeeded deploy, however many failed after
// it: the registry sweep keeps that image (EXC-540).
func TestPGDeployStore_GetLastSucceeded_BehindAnyNumberOfFailures(t *testing.T) {
	ensureProjects(t, "proj_deploy_lastok", "proj_deploy_lastok2", "proj_deploy_other")
	appStore := newPGAppStore(t)
	deployStore := apphost.NewPostgresDeployStore(sharedDB)
	app := sampleApp("proj_deploy_lastok", "app_deploy_lastok", "storefront")
	other := sampleApp("proj_deploy_lastok2", "app_deploy_lastok2", "other")
	for _, a := range []*apphost.App{app, other} {
		if err := appStore.Create(a, 1); err != nil {
			t.Fatalf("create app: %v", err)
		}
	}
	if none, err := deployStore.GetLastSucceeded(app.ProjectID, app.ID); err != nil || none != nil {
		t.Fatalf("no deploys: %+v %v", none, err)
	}
	finish := func(a *apphost.App, id, status string) *apphost.Deploy {
		deploy := sampleDeploy(a.ProjectID, a.ID, id)
		if err := deployStore.Create(deploy); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
		if err := deployStore.UpdateStatus(deploy.ID, status, "", timePtr(time.Now())); err != nil {
			t.Fatalf("finish %s: %v", id, err)
		}
		return deploy
	}
	finish(app, "old-ok", apphost.DeployStatusSucceeded)
	running := finish(app, "ok", apphost.DeployStatusSucceeded)
	for n := 0; n < 120; n++ {
		finish(app, "failed-"+strconv.Itoa(n), apphost.DeployStatusFailed)
	}
	finish(other, "other-ok", apphost.DeployStatusSucceeded)

	got, err := deployStore.GetLastSucceeded(app.ProjectID, app.ID)
	if err != nil || got == nil || got.ID != running.ID {
		t.Fatalf("last succeeded: got %+v %v, want %s", got, err, running.ID)
	}
	if got, _ := deployStore.GetLastSucceeded("proj_deploy_other", app.ID); got != nil {
		t.Errorf("another project read the app's deploy: %+v", got)
	}
}

func TestPGDeployStore_GetLastSucceeded_RefusesBadIDsAndReportsAClosedDB(t *testing.T) {
	deployStore := apphost.NewPostgresDeployStore(sharedDB)
	if _, err := deployStore.GetLastSucceeded("bad id", "app1"); err == nil {
		t.Error("an invalid project id")
	}
	if _, err := deployStore.GetLastSucceeded("proj1", "bad id"); err == nil {
		t.Error("an invalid app id")
	}
	db, err := sql.Open("postgres", "postgres://x:x@127.0.0.1:1/x?sslmode=disable")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	db.Close()
	if _, err := apphost.NewPostgresDeployStore(db).GetLastSucceeded("proj1", "app1"); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Errorf("a closed db: %v", err)
	}
}

func TestPGDeployStore_UpdateReportKeepsTheSpecAndTheStatus(t *testing.T) {
	ensureProjects(t, "proj_deploy_report")
	appStore := newPGAppStore(t)
	deployStore := apphost.NewPostgresDeployStore(sharedDB)
	app := sampleApp("proj_deploy_report", "app_deploy_report", "storefront")
	if err := appStore.Create(app, 1); err != nil {
		t.Fatalf("create app: %v", err)
	}
	deploy := sampleDeploy(app.ProjectID, app.ID, "dev-1")
	if err := deployStore.Create(deploy); err != nil {
		t.Fatalf("create deploy: %v", err)
	}
	exit := 7
	report := &apphost.DeployReport{
		Stage:     apphost.StagePreDeploy,
		PreDeploy: &apphost.PreDeployRun{Status: apphost.PreDeployFailed, ExitCode: &exit, Output: "migration 12 failed", TimeoutSeconds: 300},
		Rollback:  &apphost.RollbackReport{Outcome: apphost.RollbackNotNeeded},
	}
	if err := deployStore.UpdateReport(deploy.ID, report); err != nil {
		t.Fatalf("update report: %v", err)
	}
	got, err := deployStore.Get(app.ProjectID, app.ID, deploy.ID)
	if err != nil || got == nil {
		t.Fatalf("get: %v %v", got, err)
	}
	if got.Status != apphost.DeployStatusPending {
		t.Errorf("a report must not move the status, got %s", got.Status)
	}
	if got.Spec.Image != deploy.Spec.Image || got.Spec.Port != 8080 {
		t.Errorf("the report overwrote what the deploy ran: %+v", got.Spec)
	}
	if got.Spec.Report == nil || got.Spec.Report.PreDeploy == nil || *got.Spec.Report.PreDeploy.ExitCode != 7 ||
		got.Spec.Report.PreDeploy.Output != "migration 12 failed" || got.Spec.Report.Rollback.Outcome != apphost.RollbackNotNeeded {
		t.Fatalf("the report did not come back: %+v", got.Spec.Report)
	}
	report.Stage = apphost.StageRollout
	if err := deployStore.UpdateReport(deploy.ID, report); err != nil {
		t.Fatalf("second report: %v", err)
	}
	again, _ := deployStore.Get(app.ProjectID, app.ID, deploy.ID)
	if again.Spec.Report.Stage != apphost.StageRollout {
		t.Errorf("a later report must replace the earlier one, got %s", again.Spec.Report.Stage)
	}
	if err := deployStore.UpdateReport("no-such-deploy", report); err != nil {
		t.Errorf("a report for a missing deploy is a no-op, got %v", err)
	}
}

func newClaimableDeploy(t *testing.T, name string) (*apphost.PostgresDeployStore, *apphost.Deploy) {
	t.Helper()
	appStore := newPGAppStore(t)
	deployStore := apphost.NewPostgresDeployStore(sharedDB)
	ensureProjects(t, "proj_claim_"+name)
	app := sampleApp("proj_claim_"+name, "app_claim_"+name, "storefront")
	if err := appStore.Create(app, 1); err != nil {
		t.Fatalf("create app: %v", err)
	}
	deploy := sampleDeploy(app.ProjectID, app.ID, "dev-1")
	if err := deployStore.Create(deploy); err != nil {
		t.Fatalf("create deploy: %v", err)
	}
	return deployStore, deploy
}

func claim(t *testing.T, store *apphost.PostgresDeployStore, id, owner string, lease time.Duration) bool {
	t.Helper()
	got, err := store.ClaimWatch(id, owner, lease)
	if err != nil {
		t.Fatalf("claim as %s: %v", owner, err)
	}
	return got
}

func TestPGDeployStore_ClaimWatch_OneReplicaHoldsADeployUntilItsLeaseLapses(t *testing.T) {
	store, deploy := newClaimableDeploy(t, "lease")
	if !claim(t, store, deploy.ID, "pod-a", time.Minute) {
		t.Fatal("an unclaimed deploy was refused")
	}
	if claim(t, store, deploy.ID, "pod-b", time.Minute) {
		t.Fatal("a second replica took a deploy whose owner's lease is live")
	}
	if !claim(t, store, deploy.ID, "pod-a", time.Minute) {
		t.Fatal("the owner could not renew its own lease")
	}
	if _, err := sharedDB.Exec(`UPDATE app_deploys SET watch_until = now() - interval '1 second' WHERE id = $1`, deploy.ID); err != nil {
		t.Fatal(err)
	}
	if !claim(t, store, deploy.ID, "pod-b", time.Minute) {
		t.Fatal("a lapsed lease was not taken over")
	}
	if claim(t, store, deploy.ID, "pod-a", time.Minute) {
		t.Fatal("the replica that lost its lease took it back from the new owner")
	}
}

func TestPGDeployStore_ClaimWatch_ConcurrentClaimsHaveOneWinner(t *testing.T) {
	store, deploy := newClaimableDeploy(t, "race")
	const replicas = 8
	results := make(chan bool, replicas)
	for i := 0; i < replicas; i++ {
		owner := fmt.Sprintf("pod-%d", i)
		go func() {
			got, err := store.ClaimWatch(deploy.ID, owner, time.Minute)
			results <- err == nil && got
		}()
	}
	winners := 0
	for i := 0; i < replicas; i++ {
		if <-results {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("%d replicas claimed one deploy, want exactly 1", winners)
	}
}

func TestPGDeployStore_ClaimWatch_AFinishedDeployCannotBeClaimedAndReleaseIsTheOwners(t *testing.T) {
	store, deploy := newClaimableDeploy(t, "done")
	if !claim(t, store, deploy.ID, "pod-a", time.Minute) {
		t.Fatal("first claim refused")
	}
	if err := store.ReleaseWatch(deploy.ID, "pod-b"); err != nil {
		t.Fatal(err)
	}
	if claim(t, store, deploy.ID, "pod-b", time.Minute) {
		t.Fatal("another replica's release freed the claim")
	}
	if err := store.ReleaseWatch(deploy.ID, "pod-a"); err != nil {
		t.Fatal(err)
	}
	if !claim(t, store, deploy.ID, "pod-b", time.Minute) {
		t.Fatal("the owner's release did not free the claim")
	}
	if err := store.ReleaseWatch(deploy.ID, "pod-b"); err != nil {
		t.Fatal(err)
	}
	if err := store.Finish(deploy.ID, apphost.DeployStatusSucceeded, "", time.Now(), ""); err != nil {
		t.Fatal(err)
	}
	if claim(t, store, deploy.ID, "pod-c", time.Minute) {
		t.Fatal("a finished deploy was claimed")
	}
}

func TestPGDeployStore_ClaimWatch_ReportsAClosedDB(t *testing.T) {
	db, err := sql.Open("postgres", "postgres://x:x@127.0.0.1:1/x?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	store := apphost.NewPostgresDeployStore(db)
	if _, err := store.ClaimWatch("d", "pod-a", time.Minute); err == nil {
		t.Error("a claim on a closed database reported success")
	}
	if err := store.ReleaseWatch("d", "pod-a"); err == nil {
		t.Error("a release on a closed database reported success")
	}
}

func expireLease(t *testing.T, id string) {
	t.Helper()
	if _, err := sharedDB.Exec(`UPDATE app_deploys SET watch_until = now() - interval '1 second' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
}

func beat(t *testing.T, replica string, ago time.Duration) {
	t.Helper()
	if _, err := sharedDB.Exec(`INSERT INTO replica_heartbeats (replica, last_seen) VALUES ($1, now() - make_interval(secs => $2))
		ON CONFLICT (replica) DO UPDATE SET last_seen = EXCLUDED.last_seen`, replica, ago.Seconds()); err != nil {
		t.Fatal(err)
	}
}

// A replica that is alive but slow to renew keeps its deploy: its heartbeat is the second witness.
func TestPGDeployStore_ClaimWatch_ALapsedLeaseOfAReplicaThatStillBeatsIsNotTakenOver(t *testing.T) {
	store, deploy := newClaimableDeploy(t, "beating")
	if !claim(t, store, deploy.ID, "pod-slow", time.Minute) {
		t.Fatal("first claim refused")
	}
	expireLease(t, deploy.ID)
	beat(t, "pod-slow", 10*time.Second)
	if claim(t, store, deploy.ID, "pod-b", time.Minute) {
		t.Fatal("took the deploy of a replica whose heartbeat is fresh")
	}
	beat(t, "pod-slow", 10*time.Minute)
	if !claim(t, store, deploy.ID, "pod-b", time.Minute) {
		t.Fatal("did not take the deploy of a replica whose heartbeat stopped")
	}
}

func TestPGDeployStore_ClaimWatch_AReleasedClaimIsFreeAtOnceWhateverTheHeartbeat(t *testing.T) {
	store, deploy := newClaimableDeploy(t, "released")
	if !claim(t, store, deploy.ID, "pod-a", time.Minute) {
		t.Fatal("first claim refused")
	}
	beat(t, "pod-a", time.Second)
	if err := store.ReleaseWatch(deploy.ID, "pod-a"); err != nil {
		t.Fatal(err)
	}
	if !claim(t, store, deploy.ID, "pod-b", time.Minute) {
		t.Fatal("a released claim kept another replica waiting")
	}
}

func TestPGDeployStore_ListUnfinished_MarksTheDeploysAReplicaEverClaimed(t *testing.T) {
	store, claimed := newClaimableDeploy(t, "listed_a")
	_, untouched := newClaimableDeploy(t, "listed_b")
	_, released := newClaimableDeploy(t, "listed_c")
	if !claim(t, store, claimed.ID, "pod-a", time.Minute) || !claim(t, store, released.ID, "pod-a", time.Minute) {
		t.Fatal("claim refused")
	}
	if err := store.ReleaseWatch(released.ID, "pod-a"); err != nil {
		t.Fatal(err)
	}
	listed, err := store.ListUnfinished()
	if err != nil {
		t.Fatal(err)
	}
	flags := map[string]bool{}
	for _, d := range listed {
		flags[d.ID] = d.Claimed
	}
	if !flags[claimed.ID] || !flags[released.ID] {
		t.Errorf("a claimed or released deploy is not marked claimed: %v", flags)
	}
	if got, present := flags[untouched.ID]; !present || got {
		t.Errorf("a deploy nobody claimed is marked claimed: %v", flags)
	}
}

// Claims go through the connection they are given, not the request pool.
func TestPGDeployStore_WithClaimDB_ClaimsUseThatConnection(t *testing.T) {
	_, deploy := newClaimableDeploy(t, "claimdb")
	closed, err := sql.Open("postgres", "postgres://x:x@127.0.0.1:1/x?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	store := apphost.NewPostgresDeployStore(sharedDB).WithClaimDB(closed)
	if _, err := store.ClaimWatch(deploy.ID, "pod-a", time.Minute); err == nil {
		t.Fatal("the claim went through the request pool")
	}
	if _, err := store.ListUnfinished(); err != nil {
		t.Fatalf("everything else keeps using the request pool: %v", err)
	}
	if apphost.NewPostgresDeployStore(sharedDB).WithClaimDB(nil) == nil {
		t.Fatal("a nil claim connection must leave the store usable")
	}
}

// The heartbeat protects a lapsed claim only for one more lease: a live owner that fenced itself
// and could not release must not hold its deploy until it restarts.
func TestPGDeployStore_ClaimWatch_AFencedLiveOwnerHoldsItsDeployOnlyOneMoreLease(t *testing.T) {
	store, deploy := newClaimableDeploy(t, "bounded")
	if !claim(t, store, deploy.ID, "pod-fenced", time.Minute) {
		t.Fatal("first claim refused")
	}
	beat(t, "pod-fenced", time.Second) // alive: its heartbeat is fresh throughout
	if _, err := sharedDB.Exec(`UPDATE app_deploys SET watch_until = now() - interval '10 seconds' WHERE id = $1`, deploy.ID); err != nil {
		t.Fatal(err)
	}
	if claim(t, store, deploy.ID, "pod-b", time.Minute) {
		t.Fatal("taken over only 10s after the lease lapsed while the owner still beats")
	}
	if _, err := sharedDB.Exec(`UPDATE app_deploys SET watch_until = now() - interval '90 seconds' WHERE id = $1`, deploy.ID); err != nil {
		t.Fatal(err)
	}
	if !claim(t, store, deploy.ID, "pod-b", time.Minute) {
		t.Fatal("still held more than one lease after it lapsed, though the owner stopped working on it")
	}
}
