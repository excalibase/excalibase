//go:build integration

// Package sitebuildstest runs git builds of sites end to end against a real
// platform database, the real Sites service and a fake GitHub, with a fake cluster.
package sitebuildstest

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/gitprovider"
	"github.com/excalibase/provisioning-poc/internal/gitprovider/githubapp"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/sitebuilds"
	"github.com/excalibase/provisioning-poc/internal/sites"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/excalibase/provisioning-poc/internal/testutil/githubfake"
	"github.com/excalibase/provisioning-poc/internal/testutil/sitestest"
	"github.com/google/uuid"
	pgmod "github.com/testcontainers/testcontainers-go/modules/postgres"
)

// FakeNodeMirror is the node image mirror the harness configures: no build pulls it, a run only records it,
// and sitebuilds.NodeImage joins it with the Node major into FakeBuildImage.
const (
	FakeNodeMirror = "node"
	FakeBuildImage = FakeNodeMirror + ":22-bookworm"

	HeadSHA     = "1111111111111111111111111111111111111111"
	CallbackURL = "https://api.example.com/api/sites/github/callback"
	// siteRepoName is the repository the harness site builds from.
	siteRepoName = "acme/site"
)

var (
	sharedOnce sync.Once
	sharedDB   *postgres.Store
	sharedErr  error
)

// One migrated platform database serves the package; every test uses its own project and sites.
func platformDB(t *testing.T) *postgres.Store {
	t.Helper()
	sharedOnce.Do(func() { sharedDB, sharedErr = startPlatformDB() })
	if sharedErr != nil {
		t.Fatalf("start platform database: %v", sharedErr)
	}
	return sharedDB
}

func startPlatformDB() (*postgres.Store, error) {
	ctx := context.Background()
	password := testutil.FixturePassword("sitebuilds-itest")
	if err := imagepull.EnsureLocal(ctx, testimages.Postgres16Alpine); err != nil {
		return nil, err
	}
	container, err := containerstart.Start(ctx, func() (*pgmod.PostgresContainer, error) {
		return pgmod.Run(ctx, testimages.Postgres16Alpine, pgmod.WithDatabase("platform_test"), pgmod.WithUsername("platform"),
			pgmod.WithPassword(password), pgready.Wait())
	}, func(ctx context.Context, failed *pgmod.PostgresContainer) {
		if failed != nil {
			_ = failed.Terminate(ctx)
		}
	})
	if err != nil {
		return nil, err
	}
	host, err := container.Host(ctx)
	if err != nil {
		return nil, err
	}
	port, err := container.MappedPort(ctx, "5432/tcp")
	if err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "postgres", User: url.UserPassword("platform", password),
		Host: fmt.Sprintf("%s:%s", host, port.Port()), Path: "platform_test", RawQuery: "sslmode=disable"}
	store, err := postgres.New(dsn.String())
	if err != nil {
		return nil, err
	}
	if err := store.RelaxOrgGuardForTests(); err != nil {
		return nil, err
	}
	return store, nil
}

var nextIDs atomic.Int64

// settleQueue finishes whatever earlier tests left queued or running, so a claim here sees only this test's builds.
func settleQueue(t *testing.T, db *postgres.Store) {
	t.Helper()
	if _, err := db.DB().Exec(`UPDATE site_builds SET status = 'CANCELLED', finished_at = NOW(), lease_holder = NULL, lease_until = NULL
		WHERE status IN ('QUEUED', 'RUNNING')`); err != nil {
		t.Fatalf("settle the queue: %v", err)
	}
}

// fixedLimits sizes every build the same.
type fixedLimits struct {
	limits sitebuilds.Limits
	app    sitebuilds.AppLimits
	err    error
}

func (f fixedLimits) BuildLimits(context.Context, string) (sitebuilds.Limits, error) {
	return f.limits, f.err
}

func (f fixedLimits) LargestBuild(context.Context) (sitebuilds.BuildSize, error) {
	return sitebuilds.BuildSize{CPUMillis: 2000, Memory: "4Gi", Disk: "10Gi"}, f.err
}

func (f fixedLimits) AppBuildLimits(context.Context, string) (sitebuilds.AppLimits, error) {
	return f.app, f.err
}

func (f fixedLimits) LargestAppBuild(context.Context) (sitebuilds.BuildSize, error) {
	return sitebuilds.BuildSize{CPUMillis: 4000, Memory: "8Gi", Disk: "20Gi"}, f.err
}

var FreeLimits = sitebuilds.Limits{CPUMillis: 2000, Memory: "2Gi", Disk: "5Gi", TimeoutSeconds: 600, ProjectConcurrency: 1}

type memorySecrets struct {
	values map[string]string
	err    error
}

func (m memorySecrets) Secrets(context.Context, string) (map[string]string, error) {
	return m.values, m.err
}

// siteLimiter holds every project to a deploy rate and preview count the test sets.
type siteLimiter struct{ perHour, previews int }

func (l siteLimiter) DeployLimits(context.Context, string) (sites.Limits, error) {
	limits := sites.DefaultLimits
	limits.MaxDeploysPerHour = l.perHour
	if l.previews > 0 {
		limits.MaxPreviews = l.previews
	}
	return limits, nil
}

type Harness struct {
	t *testing.T
	// installation, siteRepo and privateRepo are this harness's own, so pushes match only its sites.
	Installation int64
	SiteRepo     int64
	PrivateRepo  int64
	Project      string
	Site         *sites.Site
	Sites        *sites.Service
	Publisher    *sitestest.Publisher
	Origins      *sitestest.Origins
	GitHub       *githubfake.GitHub
	Store        *sitebuilds.PostgresStore
	Service      *sitebuilds.Service
	Runner       *FakeRunner
	Dispatcher   *sitebuilds.Dispatcher
	User         string
	AppRunner    *FakeAppRunner
	AppPublisher *FakePublisher
	// AppPreviewService and AppStore are the previews of apps and the app rows they make; nil unless Options.AppPreviews.
	AppPreviewService *apppreviews.Service
	AppStore          *apphost.PostgresAppStore
	db                *postgres.Store
	// darken rebuilds Sites and git builds with previews dark, as after the flag is turned off.
	darken func()
}

type Options struct {
	// Previews offers branch and pull request previews (EXC-660), at MaxPreviews per project (0 is the default plan's).
	Previews    bool
	MaxPreviews int
	Members     *FakeMembers
	PerHour     int
	Secrets     map[string]string
	Limits      sitebuilds.Limits
	Slots       int
	// ServerSite makes the harness site a server-rendered one, built from a server archive (EXC-661).
	ServerSite bool
	// AppsOn switches on the appgitbuilds flag; AppLimits sizes app builds.
	AppsOn bool
	// AppPreviews also switches on the apppreviews flag and wires the previews of apps (EXC-660), at
	// MaxAppPreviews per project (0 is 3).
	AppPreviews    bool
	MaxAppPreviews int
	AppLimits      sitebuilds.AppLimits
	// OwnerSuspended, when set, puts the harness project's org under an owner whose suspension it answers (EXC-843).
	OwnerSuspended *atomic.Bool
}

// appSupportFor wires the apps a harness builds, and the previews of them when the options ask.
func appSupportFor(db *sql.DB, origins apppreviews.Origins, appStore *apphost.PostgresAppStore, options Options, limits fixedLimits, files gitprovider.FileChecker) (sitebuilds.AppSupport, *apppreviews.Service) {
	support := sitebuilds.AppSupport{Apps: appStore, Limits: limits, Files: files, Flags: appFlags(options.AppsOn, options.AppPreviews)}
	if !options.AppPreviews {
		return support, nil
	}
	previews := newAppPreviews(db, origins, appStore, options.MaxAppPreviews)
	support.Previews = previews
	support.Deploys = healthyDeploys{}
	return support, previews
}

func New(t *testing.T, options Options) *Harness {
	t.Helper()
	db := platformDB(t)
	if options.PerHour == 0 {
		options.PerHour = 30
	}
	if options.Limits.CPUMillis == 0 {
		options.Limits = FreeLimits
	}
	publisher := sitestest.NewPublisher()
	siteStore := sites.NewPostgresStore(db.DB())
	siteOptions := sites.Options{BaseDomain: "excalibase.app", SpoolDir: t.TempDir(),
		DeployLimits: siteLimiter{perHour: options.PerHour, previews: options.MaxPreviews}, MaxPreviews: 100_000}
	if options.Previews {
		siteOptions.Previews = siteStore
	}
	kind := sites.KindStatic
	if options.ServerSite {
		kind = sites.KindServer
		siteOptions.Flags, siteOptions.Code, siteOptions.OutboundWorker = features.NewStatic(features.SitesServer), siteStore, outboundWorker
		siteOptions.Outbound = &sitestest.Outbound{Worker: outboundWorker}
	}
	origins := sitestest.NewOrigins()
	siteService, err := sites.NewService(siteStore, publisher, origins, siteOptions)
	if err != nil {
		t.Fatal(err)
	}
	project := "proj-" + uuid.NewString()[:8]
	EnsureDatabaseRow(t, db, project)
	site, err := siteService.CreateKind(context.Background(), project, "s-"+uuid.NewString()[:8], kind, nil, "u-owner")
	if err != nil {
		t.Fatal(err)
	}
	settleQueue(t, db)
	ids := nextIDs.Add(10)
	installation, siteRepo, privateRepo := ids, ids+1, ids+2
	fake, client := fakeGitHub(t, installation, siteRepo, privateRepo)
	store := sitebuilds.NewPostgresStore(db.DB())
	serviceOptions := sitebuilds.Options{Mode: sitebuilds.ModeOn, CallbackURL: CallbackURL, NodeImage: FakeNodeMirror}
	if options.Members != nil {
		serviceOptions.Members = options.Members
	}
	if options.Previews {
		serviceOptions.Previews = siteService
	}
	if options.OwnerSuspended != nil {
		serviceOptions.OrgGuard = suspendedOwnerGuard(project, options.OwnerSuspended)
	}
	if options.AppLimits.CPUMillis == 0 {
		options.AppLimits = FreeAppLimits
	}
	limits := fixedLimits{limits: options.Limits, app: options.AppLimits}
	appStore := apphost.NewPostgresAppStore(db.DB())
	appSupport, appPreviews := appSupportFor(db.DB(), db, appStore, options, limits, client)
	service := sitebuilds.NewService(store, client, siteService, limits, memorySecrets{values: options.Secrets}, serviceOptions)
	service.EnableApps(appSupport)
	runner := newFakeRunner(t)
	if options.ServerSite {
		runner.Archive = sitestest.ServerDist(t, "export default { fetch() { return new Response('ssr') } }")
	}
	if options.Slots == 0 {
		options.Slots = 100
	}
	dispatcher := sitebuilds.NewDispatcher(service, runner, dispatcherOptions(project, t.TempDir(), options.Slots))
	appRunner, appPublisher := &FakeAppRunner{}, &FakePublisher{}
	dispatcher.EnableApps(appRunner, appPublisher)
	h := &Harness{t: t, Installation: installation, SiteRepo: siteRepo, PrivateRepo: privateRepo, Project: project, Site: site, Sites: siteService,
		Publisher: publisher, Origins: origins, GitHub: fake, Store: store, Service: service, Runner: runner, Dispatcher: dispatcher, User: "u-" + project,
		AppRunner: appRunner, AppPublisher: appPublisher, AppPreviewService: appPreviews, AppStore: appStore, db: db}
	h.darken = func() {
		siteOptions.PreviewsDark = true
		dark, err := sites.NewService(siteStore, publisher, origins, siteOptions)
		if err != nil {
			t.Fatal(err)
		}
		serviceOptions.Previews = dark
		h.Sites = dark
		h.Service = sitebuilds.NewService(store, client, dark, limits, memorySecrets{values: options.Secrets}, serviceOptions)
		h.Service.EnableApps(appSupport)
		h.Dispatcher = sitebuilds.NewDispatcher(h.Service, runner, dispatcherOptions(project, t.TempDir(), options.Slots))
		h.Dispatcher.EnableApps(appRunner, appPublisher)
	}
	return h
}

const outboundWorker = "excalibase-sites-outbound"

// ForgetDelivery drops a delivery's record, as when its first handling failed before recording it, so GitHub's redelivery is handled again.
func (h *Harness) ForgetDelivery(delivery string) {
	h.t.Helper()
	if _, err := h.db.DB().Exec(`DELETE FROM site_git_deliveries WHERE delivery_id = $1`, delivery); err != nil {
		h.t.Fatalf("forget delivery %s: %v", delivery, err)
	}
}

// TurnPreviewsDark is the sitepreviews flag turned off: no new previews, the held ones still cleaned up.
func (h *Harness) TurnPreviewsDark() { h.darken() }

func dispatcherOptions(project, spool string, slots int) sitebuilds.DispatcherOptions {
	return sitebuilds.DispatcherOptions{
		Slots: slots, Holder: "replica-" + project, SpoolDir: spool, StatusPoll: 10 * time.Millisecond,
		LogEvery: 10 * time.Millisecond, DeployRetry: 10 * time.Millisecond, Lease: 30 * time.Second,
		PublishWait: time.Millisecond, RequeueDelay: time.Millisecond,
		PendingGrace: 200 * time.Millisecond, ShutdownGrace: 50 * time.Millisecond,
	}
}

// fakeGitHub serves the harness's two repositories through one installation, and the App client reaching it.
func fakeGitHub(t *testing.T, installation, siteRepo, privateRepo int64) (*githubfake.GitHub, *githubapp.Client) {
	t.Helper()
	fake := githubfake.New(t)
	fake.AddInstallation(installation, "acme",
		&githubfake.Repo{ID: siteRepo, FullName: siteRepoName, DefaultBranch: "main", Branches: map[string]string{"main": HeadSHA}},
		&githubfake.Repo{ID: privateRepo, FullName: "acme/payroll", DefaultBranch: "main", Branches: map[string]string{"main": HeadSHA}})
	client, err := githubapp.New(githubapp.Config{AppID: githubfake.AppID, AppSlug: githubfake.AppSlug, ClientID: githubfake.ClientID,
		ClientSecret: githubfake.ClientSecret, PrivateKeyPEM: fake.PrivateKeyPEM, WebhookSecret: fake.WebhookSecret,
		APIURL: fake.URL(), WebURL: fake.URL()})
	if err != nil {
		t.Fatal(err)
	}
	return fake, client
}

// SignIn runs the GitHub sign-in for the harness user, who sees only acme/site.
func (h *Harness) SignIn() {
	h.t.Helper()
	started, err := h.Service.StartSignIn(context.Background(), h.User, h.Project, h.Site.ID, false)
	if err != nil {
		h.t.Fatalf("start sign-in: %v", err)
	}
	parsed, err := url.Parse(started.URL)
	if err != nil {
		h.t.Fatal(err)
	}
	code := "code-" + h.Project
	h.GitHub.AddSignIn(code, map[int64][]int64{h.Installation: {h.SiteRepo}})
	if _, err := h.Service.FinishSignIn(context.Background(), parsed.Query().Get("state"), started.BrowserKey, code); err != nil {
		h.t.Fatalf("finish sign-in: %v", err)
	}
}

func (h *Harness) Connect() *sitebuilds.ConnectResult {
	h.t.Helper()
	h.SignIn()
	settings := sitebuilds.Settings{OutputDir: "dist"}
	if h.Site.Kind == sites.KindServer {
		settings = sitebuilds.Settings{Framework: sitebuilds.FrameworkNextjs}
	}
	result, err := h.Service.Connect(context.Background(), sitebuilds.ConnectRequest{ProjectID: h.Project, SiteID: h.Site.ID,
		UserID: h.User, Repository: siteRepoName, Settings: settings})
	if err != nil {
		h.t.Fatalf("connect: %v", err)
	}
	return result
}

// signed is the headers GitHub sends with a delivery of event.
func (h *Harness) signed(event, delivery string, body []byte) http.Header {
	return http.Header{"X-Github-Event": {event}, "X-Github-Delivery": {delivery}, "X-Hub-Signature-256": {h.GitHub.Sign(body)}}
}

// Push moves the branch on GitHub, then delivers the signed push for it.
func (h *Harness) Push(branch, sha, delivery string) (int, error) {
	h.GitHub.SetBranchHead(h.SiteRepo, branch, sha)
	return h.Deliver(branch, sha, delivery)
}

// Deliver sends a signed push without moving the branch, as a replayed delivery would.
func (h *Harness) Deliver(branch, sha, delivery string) (int, error) {
	body := githubfake.PushPayload(h.Installation, h.SiteRepo, siteRepoName, branch, sha, "feat: "+sha[:4])
	header := h.signed("push", delivery, body)
	return h.Service.HandleWebhook(context.Background(), header, body)
}

// DeliverDeleted sends a signed push that deletes a branch.
func (h *Harness) DeliverDeleted(branch, delivery string) (int, error) {
	body := githubfake.DeletePayload(h.Installation, h.SiteRepo, siteRepoName, branch)
	header := h.signed("push", delivery, body)
	return h.Service.HandleWebhook(context.Background(), header, body)
}

// DeliverPullRequest sends a signed pull_request event; headRepo other than the site's repository is a fork.
func (h *Harness) DeliverPullRequest(action string, number int, sha string, headRepo int64, delivery string) (int, error) {
	body := githubfake.PullRequestPayload(githubfake.PullRequestEvent{Action: action, Installation: h.Installation, RepoID: h.SiteRepo,
		FullName: siteRepoName, Number: number, HeadSHA: sha, HeadBranch: "feat/pr", HeadRepoID: headRepo, Title: "PR " + sha[:4]})
	header := h.signed("pull_request", delivery, body)
	return h.Service.HandleWebhook(context.Background(), header, body)
}

func (h *Harness) Builds() []*sitebuilds.Build {
	h.t.Helper()
	builds, err := h.Service.ListBuilds(context.Background(), h.Project, h.Site.ID)
	if err != nil {
		h.t.Fatal(err)
	}
	return builds
}

func (h *Harness) Build(id string) *sitebuilds.Build {
	h.t.Helper()
	build, err := h.Service.GetBuild(context.Background(), h.Project, h.Site.ID, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return build
}

// RunAll starts what the caps allow and waits for those builds to finish.
func (h *Harness) RunAll() {
	h.Dispatcher.Tick(context.Background())
	h.Dispatcher.Wait()
}

// RunUntilQuiet runs builds until a pass starts none: an app builds one thing at a time, its previews included, so
// the build behind the running one is claimed on the pass after it.
func (h *Harness) RunUntilQuiet() {
	h.t.Helper()
	const passes = 6
	for range passes {
		before := h.queuedBuilds()
		h.RunAll()
		if h.queuedBuilds() == before {
			return
		}
	}
}

func (h *Harness) queuedBuilds() int {
	var queued int
	if err := h.db.DB().QueryRow(`SELECT count(*) FROM site_builds WHERE status = 'QUEUED'`).Scan(&queued); err != nil {
		h.t.Fatal(err)
	}
	return queued
}

// FakeMembers answers who connected a repository; a user listed in gone lost the developer rung.
type FakeMembers struct {
	mu   sync.Mutex
	gone map[string]bool
}

func (f *FakeMembers) Standing(_ context.Context, userID, _ string) (sitebuilds.MemberStanding, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return sitebuilds.MemberStanding{Name: "name of " + userID, CanDeploy: !f.gone[userID]}, nil
}

func (f *FakeMembers) Remove(userID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.gone == nil {
		f.gone = map[string]bool{}
	}
	f.gone[userID] = true
}

// FakeRunner stands in for the cluster: a build reaches the status its script names.
type FakeRunner struct {
	t        *testing.T
	mu       sync.Mutex
	started  []sitebuilds.RunSpec
	removed  []string
	Outcome  sitebuilds.RunStatus
	Archive  []byte
	LogText  string
	StartErr error
	// statusErr answers every status read, as an unreachable API server would.
	StatusErr error
}

func newFakeRunner(t *testing.T) *FakeRunner {
	return &FakeRunner{t: t, Outcome: sitebuilds.RunStatus{Phase: sitebuilds.RunReady}, Archive: sitestest.Dist(t, "<h1>built</h1>"),
		LogText: "== build ==\nvite v8 building for production...\n"}
}

func (f *FakeRunner) Start(_ context.Context, spec sitebuilds.RunSpec) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started = append(f.started, spec)
	return f.StartErr
}

func (f *FakeRunner) Status(context.Context, string) (sitebuilds.RunStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Outcome, f.StatusErr
}

func (f *FakeRunner) Set(outcome sitebuilds.RunStatus, statusErr error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Outcome, f.StatusErr = outcome, statusErr
}

func (f *FakeRunner) RemovedIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.removed...)
}

func (f *FakeRunner) Collect(_ context.Context, _ string, w io.Writer, limit int64) error {
	if int64(len(f.Archive)) > limit {
		return sitebuilds.ErrOutputTooLarge
	}
	_, err := w.Write(f.Archive)
	return err
}

func (f *FakeRunner) Logs(context.Context, string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.LogText, nil
}

func (f *FakeRunner) Remove(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, id)
	return nil
}

func (f *FakeRunner) ForgetCloneCredential(context.Context, string) error { return nil }

func (f *FakeRunner) Specs() []sitebuilds.RunSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sitebuilds.RunSpec(nil), f.started...)
}

func MustNotFind(t *testing.T, haystack, needle string) {
	t.Helper()
	if strings.Contains(haystack, needle) {
		t.Errorf("%q found in %q", needle, haystack)
	}
}

// suspendedOwnerGuard refuses the project while flag is set.
func suspendedOwnerGuard(project string, flag *atomic.Bool) *orgguard.Guard {
	instances := fakestore.NewInstances()
	instances.Items[project] = &domain.DatabaseInstance{ProjectID: project, OrgID: "org-suspended-owner"}
	return orgguard.New(instances, func(context.Context) (map[string]bool, error) {
		return map[string]bool{"org-suspended-owner": flag.Load()}, nil
	})
}

// healthyDeploys answers every deploy as healthy: the harness runs no containers.
type healthyDeploys struct{}

func (healthyDeploys) GetDeploy(projectID, appID, deployID string) (*apphost.Deploy, error) {
	return &apphost.Deploy{ID: deployID, AppID: appID, ProjectID: projectID, Status: apphost.DeployStatusSucceeded}, nil
}
