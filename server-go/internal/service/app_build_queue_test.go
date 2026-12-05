package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/appbuilds"
	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/appregistry"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/sitebuilds"
)

// A project's app builds follow the app_build_* columns of its plan, the image cap in bytes.
func TestAppBuildLimits_ReadTheOrganisationsPlan(t *testing.T) {
	plans := fixedTierConfigs{
		domain.Free:       {AppBuilds: config.AppBuildTierLimits{CPUMillis: 2000, Memory: "4Gi", Disk: "10Gi", TimeoutSeconds: 900, Concurrency: 1, MaxImage: "2Gi"}},
		domain.Standard:   {AppBuilds: config.AppBuildTierLimits{CPUMillis: 4000, Memory: "8Gi", Disk: "20Gi", TimeoutSeconds: 1800, Concurrency: 2, MaxImage: "5Gi", MaxBuildsPerHour: 40}},
		domain.Enterprise: {AppBuilds: config.AppBuildTierLimits{CPUMillis: 3000, Memory: "16Gi", Disk: "10Gi", TimeoutSeconds: 1800, Concurrency: 2, MaxImage: "5Gi"}},
	}
	limits := NewAppBuildLimits(fixedPlan{tier: domain.Standard}, plans)
	got, err := limits.AppBuildLimits(context.Background(), "p1")
	want := sitebuilds.AppLimits{Limits: sitebuilds.Limits{CPUMillis: 4000, Memory: "8Gi", Disk: "20Gi", TimeoutSeconds: 1800,
		ProjectConcurrency: 2}, MaxImageBytes: 5 << 30, MaxBuildsPerHour: 40}
	if err != nil || got != want {
		t.Fatalf("AppBuildLimits = %+v, %v; want %+v", got, err, want)
	}
	largest, err := limits.LargestAppBuild(context.Background())
	if err != nil || largest != (sitebuilds.BuildSize{CPUMillis: 4000, Memory: "16Gi", Disk: "20Gi"}) {
		t.Fatalf("LargestAppBuild = %+v, %v", largest, err)
	}
	for name, source := range map[string]sitebuilds.AppLimitsSource{
		"no plan":     NewAppBuildLimits(fixedPlan{err: ErrOrgTierUnresolved}, plans),
		"no tier row": NewAppBuildLimits(fixedPlan{tier: domain.Enterprise}, fixedTierConfigs{}),
		"no source":   NewAppBuildLimits(nil, plans),
	} {
		if _, err := source.AppBuildLimits(context.Background(), "p1"); !errors.Is(err, ErrOrgTierUnresolved) {
			t.Errorf("%s: err = %v, want ErrOrgTierUnresolved", name, err)
		}
	}
	broken := fixedTierConfigs{domain.Free: {AppBuilds: config.AppBuildTierLimits{CPUMillis: 1, Memory: "1Gi", Disk: "1Gi", MaxImage: "lots"}}}
	if _, err := NewAppBuildLimits(fixedPlan{tier: domain.Free}, broken).AppBuildLimits(context.Background(), "p1"); err == nil {
		t.Error("an image cap that is no size must refuse the build, never run it uncapped")
	}
	if _, err := NewAppBuildLimits(nil, fixedTierConfigs{}).LargestAppBuild(context.Background()); !errors.Is(err, ErrOrgTierUnresolved) {
		t.Errorf("no tier rows: %v", err)
	}
}

type fakeAppPublisher struct {
	result      AppBuildResult
	err         error
	checked     int64
	capacityErr error
}

func (f *fakeAppPublisher) Publish(_ context.Context, result AppBuildResult) (*apphost.Deploy, error) {
	f.result = result
	if f.err != nil {
		return nil, f.err
	}
	return &apphost.Deploy{ID: "deploy-7"}, nil
}

func (f *fakeAppPublisher) CheckCapacity(maxImage int64) error {
	f.checked = maxImage
	return f.capacityErr
}

type fakeAppGetter map[string]*apphost.App

func (f fakeAppGetter) Get(projectID, id string) (*apphost.App, error) {
	return f[projectID+"/"+id], nil
}

func TestAppBuildQueuePublisher_FindsTheAppAndNamesEachRefusal(t *testing.T) {
	app := &apphost.App{ID: "app-1", ProjectID: "p1", Name: "api"}
	apps := fakeAppGetter{"p1/app-1": app}
	publish := sitebuilds.AppPublish{BuildID: "b1", RunID: "b1-r1", ProjectID: "p1", AppID: "app-1", CommitSHA: "abc", MaxImageBytes: 1 << 30}
	inner := &fakeAppPublisher{}
	queue := newAppBuildQueuePublisher(inner, apps, nil)
	deployID, err := queue.PublishBuild(context.Background(), publish)
	if err != nil || deployID != "deploy-7" || inner.result != (AppBuildResult{BuildID: "b1-r1", ProjectID: "p1", CommitSHA: "abc", App: app, MaxImage: 1 << 30}) {
		t.Fatalf("published %+v as %q: %v", inner.result, deployID, err)
	}
	cases := map[error]sitebuilds.FailureKind{
		fmt.Errorf("%w (5 bytes)", ErrImageTooLarge):           appbuilds.FailImageTooLarge,
		fmt.Errorf("%w: 9 bytes in use", ErrRegistryFull):      appbuilds.FailRegistryFull,
		fmt.Errorf("%w: a symlink", appregistry.ErrBadArchive): appbuilds.FailBadImage,
	}
	for refusal, kind := range cases {
		inner.err = refusal
		_, err := queue.PublishBuild(context.Background(), publish)
		var failure *sitebuilds.BuildFailure
		if !errors.As(err, &failure) || failure.Kind != kind || !errors.Is(err, refusal) {
			t.Errorf("%v: %v, want kind %s", refusal, err, kind)
		}
	}
	// A full spool is not a failure: the dispatcher is told to queue the build again.
	inner.err = fmt.Errorf("%w: 1 byte free", ErrSpoolFull)
	_, err = queue.PublishBuild(context.Background(), publish)
	if !errors.Is(err, sitebuilds.ErrTryLater) || errors.As(err, new(*sitebuilds.BuildFailure)) {
		t.Errorf("a full spool: %v", err)
	}
	inner.err = errors.New("dial tcp 10.0.0.9: refused")
	if _, err := queue.PublishBuild(context.Background(), publish); err == nil || errors.As(err, new(*sitebuilds.BuildFailure)) {
		t.Errorf("an unnamed failure stays the dispatcher's to word: %v", err)
	}
	gone := publish
	gone.AppID = "deleted"
	var failure *sitebuilds.BuildFailure
	if _, err := queue.PublishBuild(context.Background(), gone); !errors.As(err, &failure) || failure.Kind != sitebuilds.FailDeploy {
		t.Errorf("an app deleted mid-build: %v", err)
	}
}

// A full registry tells the user the space in GiB, not the error's raw bytes.
func TestAppBuildQueuePublisher_AFullRegistryIsWordedInGiB(t *testing.T) {
	app := &apphost.App{ID: "app-1", ProjectID: "p1", Name: "api"}
	full := &RegistryFullError{Used: 5 << 29, Incoming: 1 << 30, Quota: 3 << 30}
	queue := newAppBuildQueuePublisher(&fakeAppPublisher{err: fmt.Errorf("publish: %w", full)}, fakeAppGetter{"p1/app-1": app}, nil)
	_, err := queue.PublishBuild(context.Background(), sitebuilds.AppPublish{BuildID: "b1", ProjectID: "p1", AppID: "app-1"})
	var failure *sitebuilds.BuildFailure
	if !errors.As(err, &failure) || failure.Kind != appbuilds.FailRegistryFull || !errors.Is(err, ErrRegistryFull) {
		t.Fatalf("%v", err)
	}
	if want := appbuilds.RegistryFullStatus(full.Used, full.Incoming, full.Quota).Detail; failure.Error() != want {
		t.Fatalf("shown %q, want %q", failure.Error(), want)
	}
}

func TestAppBuildQueuePublisher_CheckCapacityNamesASpoolTooSmall(t *testing.T) {
	inner := &fakeAppPublisher{}
	queue := newAppBuildQueuePublisher(inner, fakeAppGetter{}, nil)
	if err := queue.CheckCapacity(context.Background(), 7); err != nil || inner.checked != 7 {
		t.Fatalf("%v, checked %d", err, inner.checked)
	}
	inner.capacityErr = fmt.Errorf("%w (6 bytes on the volume)", ErrSpoolTooSmall)
	var failure *sitebuilds.BuildFailure
	err := queue.CheckCapacity(context.Background(), 7)
	if !errors.As(err, &failure) || failure.Kind != sitebuilds.FailPlatform || !strings.Contains(err.Error(), "too small") {
		t.Fatalf("a spool too small: %v", err)
	}
	if strings.Contains(err.Error(), "6 bytes") {
		t.Errorf("the customer saw the volume's size: %v", err)
	}
	inner.capacityErr = errors.New("statfs: gone")
	if err := queue.CheckCapacity(context.Background(), 7); err == nil || errors.As(err, new(*sitebuilds.BuildFailure)) {
		t.Errorf("an unread capacity stays the dispatcher's to word: %v", err)
	}
}

// A pull request's build goes to the preview's own app, never to the app it previews.
func TestAppBuildQueuePublisher_APreviewBuildDeploysToThePreviewApp(t *testing.T) {
	parent := &apphost.App{ID: "app-1", ProjectID: "p1", Name: "api"}
	sibling := &apphost.App{ID: "pv-prev-9", ProjectID: "p1", Name: "pv--prev9", PreviewOf: "app-1"}
	inner := &fakeAppPublisher{}
	order := []string{}
	queue := newAppBuildQueuePublisher(inner, fakeAppGetter{"p1/app-1": parent, "p1/pv-prev-9": sibling}, &fakePreviewEnv{order: &order})
	publish := sitebuilds.AppPublish{BuildID: "b1", ProjectID: "p1", AppID: "app-1", PreviewID: "prev-9", CommitSHA: "abc", MaxImageBytes: 1 << 30}
	if _, err := queue.PublishBuild(context.Background(), publish); err != nil {
		t.Fatal(err)
	}
	if inner.result.App != sibling {
		t.Fatalf("published to %+v, want the preview's app", inner.result.App)
	}
	publish.PreviewID = "gone"
	var failure *sitebuilds.BuildFailure
	if _, err := queue.PublishBuild(context.Background(), publish); !errors.As(err, &failure) || failure.Kind != sitebuilds.FailDeploy {
		t.Errorf("a preview removed mid-build: %v", err)
	}
}

type fakePreviewEnv struct {
	parent, preview *apphost.App
	err             error
	order           *[]string
}

func (f *fakePreviewEnv) Sync(_ context.Context, parent, preview *apphost.App) error {
	f.parent, f.preview = parent, preview
	*f.order = append(*f.order, "sync")
	return f.err
}

type orderedAppPublisher struct {
	fakeAppPublisher
	order *[]string
}

func (o *orderedAppPublisher) Publish(ctx context.Context, result AppBuildResult) (*apphost.Deploy, error) {
	*o.order = append(*o.order, "publish")
	return o.fakeAppPublisher.Publish(ctx, result)
}

func previewPublishBed(t *testing.T) (appBuildQueuePublisher, *fakePreviewEnv, *orderedAppPublisher, sitebuilds.AppPublish) {
	t.Helper()
	order := []string{}
	parent := &apphost.App{ID: "app-1", ProjectID: "p1", Name: "api", Port: 8080}
	preview := &apphost.App{ID: apphost.PreviewAppID("abc"), ProjectID: "p1", Name: "pv-aaaaaaaaaaaaaaaaaaaaaaaaaa", PreviewOf: "app-1"}
	apps := fakeAppGetter{"p1/app-1": parent, "p1/" + preview.ID: preview}
	sync := &fakePreviewEnv{order: &order}
	inner := &orderedAppPublisher{order: &order}
	queue := newAppBuildQueuePublisher(inner, apps, sync)
	return *queue, sync, inner, sitebuilds.AppPublish{BuildID: "b1", ProjectID: "p1", AppID: "app-1", PreviewID: "abc", CommitSHA: "abc"}
}

func TestAppBuildQueuePublisher_APreviewGetsItsVariablesBeforeItsImageDeploys(t *testing.T) {
	queue, sync, inner, publish := previewPublishBed(t)
	if _, err := queue.PublishBuild(context.Background(), publish); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(*sync.order, ","); got != "sync,publish" {
		t.Fatalf("order %s: the variables must be in place before the deploy", got)
	}
	if sync.parent.ID != "app-1" || sync.preview.PreviewOf != "app-1" || inner.result.App.ID != sync.preview.ID {
		t.Fatalf("synced %+v for %+v, deployed to %+v", sync.parent, sync.preview, inner.result.App)
	}
}

func TestAppBuildQueuePublisher_APreviewWhoseVariablesFailDeploysNothing(t *testing.T) {
	queue, sync, inner, publish := previewPublishBed(t)
	sync.err = errors.New("preview variable STRIPE_KEY has no value to copy: set it again")
	_, err := queue.PublishBuild(context.Background(), publish)
	var failure *sitebuilds.BuildFailure
	if !errors.As(err, &failure) || failure.Kind != sitebuilds.FailDeploy || !strings.Contains(err.Error(), "STRIPE_KEY") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(strings.Join(*sync.order, ","), "publish") {
		t.Fatalf("deployed anyway: %v", *sync.order)
	}
	_ = inner
}

func TestAppBuildQueuePublisher_APreviewWithNoVariableSupportIsRefused(t *testing.T) {
	queue, _, inner, publish := previewPublishBed(t)
	queue.previewEnv = nil
	var failure *sitebuilds.BuildFailure
	if _, err := queue.PublishBuild(context.Background(), publish); !errors.As(err, &failure) || failure.Kind != sitebuilds.FailDeploy {
		t.Fatalf("err = %v", err)
	}
	if len(*inner.order) != 0 {
		t.Fatal("deployed without being able to apply variables")
	}
}

func TestAppBuildQueuePublisher_AnOrdinaryBuildNeverSyncsVariables(t *testing.T) {
	queue, sync, _, publish := previewPublishBed(t)
	publish.PreviewID = ""
	if _, err := queue.PublishBuild(context.Background(), publish); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(*sync.order, ","); got != "publish" {
		t.Fatalf("order %s", got)
	}
}

// refreshingGetter answers a fresher copy of the preview app once its variables were written.
type refreshingGetter struct {
	fakeAppGetter
	synced *bool
	fresh  *apphost.App
}

func (r refreshingGetter) Get(projectID, id string) (*apphost.App, error) {
	if *r.synced && id == r.fresh.ID {
		return r.fresh, nil
	}
	return r.fakeAppGetter.Get(projectID, id)
}

type markingSync struct{ synced *bool }

func (m markingSync) Sync(context.Context, *apphost.App, *apphost.App) error {
	*m.synced = true
	return nil
}

func TestAppBuildQueuePublisher_APreviewDeploysTheAppAsStoredAfterItsVariablesWereWritten(t *testing.T) {
	parent := &apphost.App{ID: "app-1", ProjectID: "p1", Name: "api"}
	stale := &apphost.App{ID: apphost.PreviewAppID("abc"), ProjectID: "p1", PreviewOf: "app-1", Version: 1}
	fresh := &apphost.App{ID: stale.ID, ProjectID: "p1", PreviewOf: "app-1", Version: 2}
	synced := false
	getter := refreshingGetter{fakeAppGetter: fakeAppGetter{"p1/app-1": parent, "p1/" + stale.ID: stale}, synced: &synced, fresh: fresh}
	inner := &fakeAppPublisher{}
	queue := newAppBuildQueuePublisher(inner, getter, markingSync{synced: &synced})
	if _, err := queue.PublishBuild(context.Background(), sitebuilds.AppPublish{BuildID: "b1", ProjectID: "p1", AppID: "app-1", PreviewID: "abc"}); err != nil {
		t.Fatal(err)
	}
	if inner.result.App != fresh {
		t.Fatalf("deployed the copy read before the variables were written: version %d", inner.result.App.Version)
	}
}
