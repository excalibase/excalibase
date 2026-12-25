package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/pgroles"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/tenantcert"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

func TestStopReplicationRemovesTheWatcher(t *testing.T) {
	h := newRegistrationHarness(t)
	inst := restoredInstance()
	if err := h.svc.StopReplication(context.Background(), inst); !errors.Is(err, ErrReplicationRestartUnavailable) {
		t.Fatalf("without a provisioner: %v", err)
	}
	h.svc.factory = provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(h.kube, "/charts/excalibase-watcher"))
	if err := h.svc.StopReplication(context.Background(), inst); err != nil {
		t.Fatalf("StopReplication: %v", err)
	}
	if !strings.Contains(strings.Join(h.kube.Calls, ","), "UninstallHelmChart:"+inst.Namespace+"/excalibase-watcher") {
		t.Errorf("calls=%v", h.kube.Calls)
	}
}

func TestInPlaceRestoreErrorReadsAsItsPublicText(t *testing.T) {
	cause := errors.New("cluster never ready")
	err := &InPlaceRestoreError{Public: "the restore did not complete", Cause: cause}
	if !errors.Is(err, cause) || err.Error() != "the restore did not complete: cluster never ready" {
		t.Errorf("got %q", err.Error())
	}
	if (&InPlaceRestoreError{Public: "only"}).Error() != "only" {
		t.Error("without a cause the public text stands alone")
	}
}

func TestReapplyCredentialsSetsTheFiledPasswordsBack(t *testing.T) {
	h := newRotationHarness(t)
	inst, _ := h.store.FindByProjectID(rotProject)

	if err := h.svc.ReapplyCredentials(context.Background(), inst); err != nil {
		t.Fatalf("ReapplyCredentials: %v", err)
	}
	reset, _ := previewBatches(t, h.kube.ExecStdin)
	sql := reset
	for _, want := range []string{rotOwner, roleAuthAdmin, roleApp} {
		assertSetsVerifierOf(t, sql, want, testutil.FixturePassword(want))
		assertNoPassword(t, "the batch", sql, map[string]string{want: testutil.FixturePassword(want)})
	}
	if !strings.Contains(sql, pgroles.QuietSessionSQL()) {
		t.Error("the batch must silence statement logging before it names a verifier")
	}
	if !strings.Contains(h.kube.Calls[len(h.kube.Calls)-1], rotPod) {
		t.Errorf("run on the primary: %v", h.kube.Calls)
	}
}

// A role that signs in with its certificate has no password to set.
func TestReapplyCredentialsSkipsCertificateRoles(t *testing.T) {
	h := newRotationHarness(t)
	h.vault.data[rotAppCurrent] = tenantcert.Material{Cert: "cert", Key: "key", RootCert: "ca"}.AddTo(h.vault.data[rotAppCurrent])
	inst, _ := h.store.FindByProjectID(rotProject)
	if err := h.svc.ReapplyCredentials(context.Background(), inst); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(h.kube.ExecStdin[0], hexOf(roleApp)) {
		t.Error("a certificate role's password must not be set")
	}
}

func TestReapplyCredentialsDoesNotLeakPasswordsInErrors(t *testing.T) {
	h := newRotationHarness(t)
	h.kube.ExecError[rotPod] = errors.New("psql failed: " + testutil.FixturePassword(rotOwner))
	inst, _ := h.store.FindByProjectID(rotProject)

	err := h.svc.ReapplyCredentials(context.Background(), inst)
	if err == nil {
		t.Fatal("want an error")
	}
	if strings.Contains(err.Error(), testutil.FixturePassword(rotOwner)) {
		t.Fatalf("password leaked: %v", err)
	}
}

func TestHoldForInPlaceRestoreAdmitsRunningAndInterruptedProjects(t *testing.T) {
	h := newRotationHarness(t)
	ctx := context.Background()

	inst, release, err := h.svc.HoldForInPlaceRestore(ctx, rotProject)
	if err != nil || inst.ProjectID != rotProject {
		t.Fatalf("an ACTIVE project is admitted: %v", err)
	}
	if _, _, err := h.svc.HoldForInPlaceRestore(ctx, rotProject); !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("a held project is busy, got %v", err)
	}
	release()

	row, _ := h.store.FindByProjectID(rotProject)
	row.Status, row.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped
	_ = h.store.Update(row)
	_, release, err = h.svc.HoldForInPlaceRestore(ctx, rotProject)
	if err != nil {
		t.Fatalf("a project an earlier restore left stopped is admitted: %v", err)
	}
	release()

	for _, status := range []string{string(domain.StatusPaused), string(domain.StatusRestoring), string(domain.StatusDeleting)} {
		row.Status, row.CurrentStep = status, ""
		_ = h.store.Update(row)
		if _, _, err := h.svc.HoldForInPlaceRestore(ctx, rotProject); err == nil {
			t.Errorf("%s must not be admitted", status)
		}
	}
}

func TestAnnounceDatabaseReplacedEvictsTheSchemaCaches(t *testing.T) {
	h := newRotationHarness(t)
	h.svc.AnnounceDatabaseReplaced(context.Background(), rotProject)
	// Auth ignores a schema change, so it is told by the event it drops its pool on: the replaced database
	// may be older than its sign-in tables (EXC-1295).
	if len(h.events.events) != 2 || h.events.events[1] != announcedAuthChange(rotProject) {
		t.Fatalf("events: %v", h.events.events)
	}
	evt := h.events.events[0]
	if evt.ProjectID != rotProject || evt.Kind != domain.SchemaChangeKind || evt.Op != domain.OpChangeUpdate {
		t.Errorf("event %+v", evt)
	}
	h.svc.SetProjectEventPublisher(nil)
	h.svc.AnnounceDatabaseReplaced(context.Background(), rotProject) // no publisher: nothing to do
}

func hexOf(s string) string {
	const digits = "0123456789abcdef"
	out := make([]byte, 0, len(s)*2)
	for _, b := range []byte(s) {
		out = append(out, digits[b>>4], digits[b&0xf])
	}
	return string(out)
}

// EXC-593: a single host's rebuilt Postgres gets the filed passwords back in
// its own container, the way a cluster's primary does.
func TestReapplyCredentialsOnASingleHostRunsInTheProjectsContainer(t *testing.T) {
	h := newRotationHarness(t)
	engine := newHostEngine()
	h.svc.SetDockerClient(engine)
	inst, _ := h.store.FindByProjectID(rotProject)
	inst.DeploymentMode = domain.ModeDocker
	inst.Namespace = "excalibase-" + rotProject + "-postgres"
	if err := h.svc.ReapplyCredentials(context.Background(), inst); err != nil {
		t.Fatalf("ReapplyCredentials: %v", err)
	}
	if len(engine.stdin) == 0 || len(h.kube.ExecStdin) != 0 {
		t.Fatalf("container batches %d, cluster batches %d", len(engine.stdin), len(h.kube.ExecStdin))
	}
	for _, want := range []string{rotOwner, roleAuthAdmin, roleApp} {
		assertSetsVerifierOf(t, engine.stdin[0], want, testutil.FixturePassword(want))
	}
}

type fakePreviewLogins struct {
	ids []string
	err error
}

func (f fakePreviewLogins) PreviewIDs(context.Context, string) ([]string, error) { return f.ids, f.err }

const (
	livePreviewID = "0b7f2c1e-9a4d-4f6b-8c3a-1d2e3f4a5b6c"
	liveRole      = "excalibase_preview_0b7f2c1e9a4d4f6b8c3a1d2e3f4a5b6c"
)

// EXC-660: a restore brings back the preview logins of its time; one with no live preview record is dropped before
// the database is served, one with a record is kept.
func TestReapplyCredentialsDropsPreviewLoginsWithNoLivePreview(t *testing.T) {
	for name, tc := range map[string]struct {
		source   PreviewLoginSource
		wantKept bool
	}{
		"a live preview keeps its login": {fakePreviewLogins{ids: []string{livePreviewID}}, true},
		"no previews keeps none":         {fakePreviewLogins{}, false},
		"no source keeps none":           {nil, false},
		"a failed read keeps none":       {fakePreviewLogins{err: errors.New("platform db down")}, false},
	} {
		t.Run(name, func(t *testing.T) {
			h := newRotationHarness(t)
			h.svc.SetPreviewLogins(tc.source)
			inst, _ := h.store.FindByProjectID(rotProject)
			if err := h.svc.ReapplyCredentials(context.Background(), inst); err != nil {
				t.Fatalf("ReapplyCredentials: %v", err)
			}
			assertPreviewPurgeBatches(t, h.kube, tc.wantKept)
		})
	}
}

func TestProjectRoleSQL_DropsEveryPreviewLoginOfARestoredCopyOnly(t *testing.T) {
	creds := projectRoleCredentials{authPassword: "a", appPassword: "b", watcherPassword: "c"}
	restored := mustProjectRoleSQL(t, projectRoleSpec{databaseName: "app", adminUsername: "owner", restored: true}, creds, "pub")
	if !strings.Contains(restored, "excalibase_preview_purge") {
		t.Error("a copy restored from a backup keeps the source's preview logins")
	}
	fresh := mustProjectRoleSQL(t, projectRoleSpec{databaseName: "app", adminUsername: "owner"}, creds, "pub")
	if strings.Contains(fresh, "excalibase_preview_purge") {
		t.Error("a new project runs the purge")
	}
}

// previewBatches splits the statements a ReapplyCredentials sent into the batch that resets the passwords and the one that purges.
func previewBatches(t *testing.T, statements []string) (reset, purge string) {
	t.Helper()
	for _, sql := range statements {
		switch {
		case strings.Contains(sql, "excalibase_preview_purge"):
			purge = sql
		case strings.Contains(sql, "excalibase_preview_lock"):
			reset = sql
		}
	}
	if reset == "" || purge == "" {
		t.Fatalf("want a reset batch and a purge batch, got %d statements", len(statements))
	}
	return reset, purge
}

type purgeFailingKube struct{ *k8s.MockClient }

func (k purgeFailingKube) ExecInPodStdin(ctx context.Context, namespace, pod, container string, cmd []string, stdin string) (string, error) {
	if strings.Contains(stdin, "excalibase_preview_purge") {
		return "", errors.New("cannot drop role: owner of large object")
	}
	return k.MockClient.ExecInPodStdin(ctx, namespace, pod, container, cmd, stdin)
}

// A purge that cannot finish must not undo the password reset, and the logins it could not drop are already locked.
func TestReapplyCredentialsAFailedPurgeLeavesPasswordsSetAndLoginsLocked(t *testing.T) {
	h := newRotationHarness(t)
	h.svc.k8sClient = purgeFailingKube{h.kube}
	inst, _ := h.store.FindByProjectID(rotProject)
	err := h.svc.ReapplyCredentials(context.Background(), inst)
	if err == nil || !strings.Contains(err.Error(), "preview") {
		t.Fatalf("a purge that failed was not reported: %v", err)
	}
	var reset string
	for _, sql := range h.kube.ExecStdin {
		if strings.Contains(sql, "excalibase_preview_lock") {
			reset = sql
		}
	}
	if reset == "" {
		t.Fatal("the logins were not locked before the purge")
	}
	assertSetsVerifierOf(t, reset, roleApp, testutil.FixturePassword(roleApp))
}

func assertPreviewPurgeBatches(t *testing.T, kube *k8s.MockClient, wantKept bool) {
	t.Helper()
	reset, purge := previewBatches(t, kube.ExecStdin)
	if strings.Contains(reset, "excalibase_preview_purge") {
		t.Fatal("the purge runs in the batch that sets the passwords, where a failed drop blocks them")
	}
	if !strings.Contains(reset, "excalibase_preview_lock") {
		t.Fatal("the logins with no preview are not locked before anything else can fail")
	}
	for name, sql := range map[string]string{"lock": reset, "purge": purge} {
		if got := strings.Contains(sql, "'"+liveRole+"'"); got != wantKept {
			t.Errorf("%s: live login named as kept = %v, want %v", name, got, wantKept)
		}
	}
	if !slices.ContainsFunc(kube.ExecCommands, func(c string) bool { return strings.Contains(c, "-d dbname='app'") }) {
		t.Errorf("the purge ran outside the project's database: %v", kube.ExecCommands)
	}
}
