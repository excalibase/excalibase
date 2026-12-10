package sitebuilds

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/gitprovider"
	"github.com/excalibase/provisioning-poc/internal/trust"
)

const prCommit = "2222222222222222222222222222222222222222"

// fakeAppPreviews stands in for apppreviews.Service.
type fakeAppPreviews struct {
	mu       sync.Mutex
	opened   []apppreviews.Request
	removed  []int
	ready    map[string]string
	failed   map[string]string
	openErr  error
	openWith *apppreviews.Preview
	// listed, used and max answer the overview; removedIDs are what a direct removal took; removeErr answers it.
	listed     []*apppreviews.Preview
	used, max  int
	removedIDs []string
	removeErr  error
	// apiAccess records AllowAPIAccess by preview id; withdrawn counts WithdrawAPIAccess; removedAll are the apps whose previews all went.
	apiAccess  map[string]bool
	withdrawn  int
	removedAll []string
	allowErr   error
	// allowCalls are the AllowAPIAccess answers in order; onAllow runs inside each, to change the world mid-grant;
	// failRemoveAllOn makes the nth RemoveAllOnDisconnect fail (1-based).
	allowCalls      []bool
	onAllow         func(allow bool)
	failRemoveAllOn int
	// readyErr and failBuildingErr answer the conditional settling calls, as when another replica got there first.
	readyErr, failBuildingErr error
}

func (f *fakeAppPreviews) AllowAPIAccess(_ context.Context, _, _, id string, allow bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.apiAccess == nil {
		f.apiAccess = map[string]bool{}
	}
	f.apiAccess[id] = allow
	f.allowCalls = append(f.allowCalls, allow)
	if f.onAllow != nil {
		f.onAllow(allow)
	}
	return f.allowErr
}

func (f *fakeAppPreviews) WithdrawAPIAccess(context.Context, string, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.withdrawn++
	return f.allowErr
}

func (f *fakeAppPreviews) RemoveAllOnDisconnect(_ context.Context, _, appID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removedAll = append(f.removedAll, appID)
	if f.failRemoveAllOn == len(f.removedAll) {
		return errors.New("cluster unreachable")
	}
	return f.removeErr
}

func (f *fakeAppPreviews) List(context.Context, string, string) ([]*apppreviews.Preview, error) {
	return f.listed, nil
}

func (f *fakeAppPreviews) Usage(context.Context, string) (int, int, error) { return f.used, f.max, nil }

func (f *fakeAppPreviews) RemoveOnRequest(_ context.Context, _, _, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removedIDs = append(f.removedIDs, id)
	return f.removeErr
}

func (f *fakeAppPreviews) Open(_ context.Context, request apppreviews.Request) (*apppreviews.Preview, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opened = append(f.opened, request)
	if f.openErr != nil {
		return nil, f.openErr
	}
	if f.openWith != nil {
		return f.openWith, nil
	}
	return &apppreviews.Preview{ID: "pv-id-1", AppID: request.AppID, ProjectID: request.ProjectID, Number: request.Number,
		Hostname: "pv--abc-a.apps.test", Status: apppreviews.StatusBuilding, CommitSHA: request.CommitSHA}, nil
}

func (f *fakeAppPreviews) RemoveByNumber(_ context.Context, _, _ string, number int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, number)
	return nil
}

func (f *fakeAppPreviews) Ready(_ context.Context, projectID, appID, id, sha, _ string) (*apppreviews.Preview, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.readyErr != nil {
		return nil, f.readyErr
	}
	if f.ready == nil {
		f.ready = map[string]string{}
	}
	f.ready[id] = sha
	return &apppreviews.Preview{ID: id, AppID: appID, ProjectID: projectID, Hostname: "pv--abc-a.apps.test", Status: apppreviews.StatusReady, DeployedSHA: sha}, nil
}

// FailBuilding is the conditional failure: refused with failBuildingErr when another replica settled the preview first.
func (f *fakeAppPreviews) FailBuilding(ctx context.Context, projectID, id, _, _, reason string) error {
	f.mu.Lock()
	err := f.failBuildingErr
	f.mu.Unlock()
	if err != nil {
		return err
	}
	return f.Fail(ctx, projectID, id, reason)
}

func (f *fakeAppPreviews) Fail(_ context.Context, _, id, reason string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failed == nil {
		f.failed = map[string]string{}
	}
	f.failed[id] = reason
	return nil
}

// prBed is a bed with app previews on and the app's pull request mode set.
func prBed(t *testing.T, mode string) (*testBed, *fakeAppPreviews) {
	t.Helper()
	bed := newTestBed(true)
	previews := &fakeAppPreviews{}
	bed.service.EnableApps(AppSupport{Apps: fakeApps{}, Limits: fakeLimits{}, Files: bed.provider, Previews: previews, Deploys: &fakeDeploys{},
		Flags: features.NewStatic(features.AppGitBuilds, features.AppPreviews)})
	bed.connectApp(AppSettings{})
	if err := bed.store.SaveAppPreviewMode(context.Background(), testProject, testApp, mode); err != nil {
		t.Fatal(err)
	}
	bed.provider.pull = gitprovider.PullRequestState{Open: true, HeadSHA: prCommit}
	return bed, previews
}

func (b *testBed) pullRequestEvent(action string, number int, delivery string) {
	b.provider.event = gitprovider.Event{DeliveryID: delivery, PullRequest: &gitprovider.PullRequest{Action: action, InstallationID: testInstall,
		RepositoryID: testRepoID, Repository: testRepo, Number: number, Commit: gitprovider.Commit{SHA: prCommit, Message: "feat: preview me"}}}
}

func (b *testBed) deliver(t *testing.T) int {
	t.Helper()
	queued, err := b.service.HandleWebhook(context.Background(), nil, nil)
	if err != nil {
		t.Fatalf("HandleWebhook: %v", err)
	}
	return queued
}

func TestPullRequest_OpenedQueuesOneAppPreviewBuild(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	bed.pullRequestEvent(gitprovider.PullRequestOpened, 12, "d-pr-1")
	if queued := bed.deliver(t); queued != 1 {
		t.Fatalf("queued %d, want 1", queued)
	}
	if len(previews.opened) != 1 || previews.opened[0].Number != 12 || previews.opened[0].AppID != testApp ||
		previews.opened[0].CommitSHA != prCommit || previews.opened[0].FromFork {
		t.Fatalf("opened = %+v", previews.opened)
	}
	builds := bed.store.queuedOf(KindApp)
	if len(builds) != 1 {
		t.Fatalf("%d app builds", len(builds))
	}
	build := builds[0]
	if build.Trigger != TriggerPreview || build.PreviewID != "pv-id-1" || build.AppID != testApp || build.Status != StatusQueued ||
		build.Preview == nil || build.Preview.Ref != "12" || build.Preview.FromFork || build.CommitSHA != prCommit {
		t.Fatalf("build = %+v preview %+v", build, build.Preview)
	}
}

func TestPullRequest_ForkIsNeverPreviewedWhateverTheOptIns(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	_ = bed.store.SaveAppPreviewAccess(context.Background(), testProject, testApp, PreviewAccess{Secrets: true, PublicLinks: true})
	bed.provider.pull.FromFork = true
	bed.pullRequestEvent(gitprovider.PullRequestOpened, 13, "d-pr-fork")
	if queued := bed.deliver(t); queued != 0 || len(previews.opened) != 0 || len(bed.store.queuedOf(KindApp)) != 0 {
		t.Fatalf("a fork pull request: queued %d, opened %d, builds %d", queued, len(previews.opened), len(bed.store.queuedOf(KindApp)))
	}
}

func TestPullRequest_OffMeansNoPreview(t *testing.T) {
	bed, previews := prBed(t, PreviewModeOff)
	bed.pullRequestEvent(gitprovider.PullRequestOpened, 14, "d-pr-off")
	if queued := bed.deliver(t); queued != 0 || len(previews.opened) != 0 {
		t.Fatalf("queued %d, opened %d with previews off", queued, len(previews.opened))
	}
}

func TestPullRequest_FlagOffMeansNoPreview(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	bed.service.EnableApps(AppSupport{Apps: fakeApps{}, Limits: fakeLimits{}, Files: bed.provider, Previews: previews, Deploys: &fakeDeploys{},
		Flags: features.NewStatic(features.AppGitBuilds)})
	bed.pullRequestEvent(gitprovider.PullRequestOpened, 15, "d-pr-flag")
	if queued := bed.deliver(t); queued != 0 || len(previews.opened) != 0 {
		t.Fatalf("queued %d, opened %d with the flag off", queued, len(previews.opened))
	}
}

func TestPullRequest_AnEventForAHeadThatMovedOnIsIgnored(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	bed.provider.pull.HeadSHA = "3333333333333333333333333333333333333333"
	bed.pullRequestEvent(gitprovider.PullRequestSynchronize, 16, "d-pr-old")
	if queued := bed.deliver(t); queued != 0 || len(previews.opened) != 0 {
		t.Fatalf("queued %d, opened %d for an old head", queued, len(previews.opened))
	}
	bed.provider.pull.Open = false
	bed.provider.pull.HeadSHA = prCommit
	bed.pullRequestEvent(gitprovider.PullRequestOpened, 16, "d-pr-shut")
	if queued := bed.deliver(t); queued != 0 || len(previews.opened) != 0 {
		t.Fatalf("queued %d for a closed pull request", queued)
	}
}

func TestPullRequest_ClosedRemovesThePreviewOnlyOnceTheHostSaysClosed(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	bed.pullRequestEvent(gitprovider.PullRequestClosed, 17, "d-pr-close-replay")
	bed.deliver(t)
	if len(previews.removed) != 0 {
		t.Fatalf("a close event for an open pull request removed %v", previews.removed)
	}
	bed.provider.pull.Open = false
	bed.pullRequestEvent(gitprovider.PullRequestClosed, 17, "d-pr-close")
	bed.deliver(t)
	if len(previews.removed) != 1 || previews.removed[0] != 17 {
		t.Fatalf("removed = %v", previews.removed)
	}
}

func TestPullRequest_ClosedRemovesEvenWhenPreviewsAreSwitchedOff(t *testing.T) {
	bed, previews := prBed(t, PreviewModeOff)
	bed.provider.pull.Open = false
	bed.pullRequestEvent(gitprovider.PullRequestClosed, 18, "d-pr-close-off")
	bed.deliver(t)
	if len(previews.removed) != 1 {
		t.Fatalf("a held preview stays after its pull request closed with previews off: %v", previews.removed)
	}
}

func TestPullRequest_ARefusedOpenIsAFailedBuildAndAFailureStatus(t *testing.T) {
	for name, refusal := range map[string]error{
		"cap":     apppreviews.ErrLimitReached,
		"install": apppreviews.ErrInstallFull,
		"nobox":   apppreviews.ErrNoContainer,
		"limited": &trust.VerificationRequiredError{Message: "verify your account"},
	} {
		bed, previews := prBed(t, PreviewModePullRequests)
		previews.openErr = refusal
		bed.pullRequestEvent(gitprovider.PullRequestOpened, 19, "d-pr-refused")
		if queued := bed.deliver(t); queued != 0 {
			t.Errorf("%s: queued %d", name, queued)
		}
		builds := bed.store.queuedOf(KindApp)
		if len(builds) != 1 || builds[0].Status != StatusFailed || builds[0].FailureReason == "" || builds[0].PreviewID != "" {
			t.Errorf("%s: builds = %+v", name, builds)
		}
		if name == "limited" && len(builds) == 1 && builds[0].FailureReason != "previews need a verified account; see Studio" {
			t.Errorf("a commit would read %q", builds[0].FailureReason)
		}
		if statuses := bed.provider.postedStatuses(); len(statuses) != 1 || statuses[0].State != gitprovider.StatusFailure {
			t.Errorf("%s: statuses = %+v", name, statuses)
		}
	}
}

func TestPullRequest_AnAppThatIsGoneGetsNoBuildAndNoError(t *testing.T) {
	for name, gone := range map[string]error{"racing delete": apppreviews.ErrNotFound, "missing": apphost.ErrAppNotFound, "deleting": apppreviews.ErrAppDeleting} {
		bed, previews := prBed(t, PreviewModePullRequests)
		previews.openErr = gone
		bed.pullRequestEvent(gitprovider.PullRequestOpened, 22, "d-pr-gone-"+name)
		if queued := bed.deliver(t); queued != 0 {
			t.Fatalf("%s: queued %d", name, queued)
		}
		if builds := bed.store.queuedOf(KindApp); len(builds) != 0 {
			t.Errorf("%s: a build for an app that is gone: %+v", name, builds)
		}
	}
}

func TestPullRequest_APreviewThatFoundNoRoomIsAFailedBuildThatNeverRuns(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	previews.openWith = &apppreviews.Preview{ID: "pv-id-2", AppID: testApp, ProjectID: testProject, Number: 20,
		Status: apppreviews.StatusFailed, FailureReason: apppreviews.FailureNoRoom}
	bed.pullRequestEvent(gitprovider.PullRequestOpened, 20, "d-pr-noroom")
	if queued := bed.deliver(t); queued != 0 {
		t.Fatalf("queued %d", queued)
	}
	if builds := bed.store.queuedOf(KindApp); len(builds) != 1 || builds[0].Status != StatusFailed || builds[0].PreviewID != "pv-id-2" {
		t.Fatalf("builds = %+v", builds)
	}
	bed.runAll()
	if len(bed.apps.started()) != 0 {
		t.Fatal("a build that found no room ran")
	}
	statuses := bed.provider.postedStatuses()
	if len(statuses) != 1 || statuses[0].State != gitprovider.StatusFailure || statuses[0].Description != apppreviews.FailureNoRoom {
		t.Fatalf("statuses = %+v", statuses)
	}
}

func TestPullRequest_ARedeliveredEventQueuesNothingTwice(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	bed.pullRequestEvent(gitprovider.PullRequestOpened, 21, "d-pr-twice")
	if queued := bed.deliver(t); queued != 1 {
		t.Fatalf("first delivery queued %d", queued)
	}
	if queued := bed.deliver(t); queued != 0 {
		t.Fatalf("a replay queued %d", queued)
	}
	if len(previews.opened) != 1 {
		t.Fatalf("a replay opened the preview again (%d opens): it would put a READY preview back to BUILDING", len(previews.opened))
	}
}

// openedBuild opens a pull request's preview and answers the queued build.
func openedBuild(t *testing.T, bed *testBed, number int) {
	t.Helper()
	bed.pullRequestEvent(gitprovider.PullRequestOpened, number, "d-run-"+string(rune('a'+number)))
	if queued := bed.deliver(t); queued != 1 {
		t.Fatalf("queued %d", queued)
	}
}

func TestPreviewBuild_DeploysToThePreviewsAppAndMarksItReady(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	openedBuild(t, bed, 30)
	bed.runAll()
	if len(bed.publisher.published) != 1 {
		t.Fatalf("published %d", len(bed.publisher.published))
	}
	published := bed.publisher.published[0]
	if published.AppID != testApp || published.PreviewID != "pv-id-1" {
		t.Fatalf("publish = %+v, want the parent app and the preview id", published)
	}
	if previews.ready["pv-id-1"] != prCommit {
		t.Fatalf("ready = %v", previews.ready)
	}
	statuses := bed.provider.postedStatuses()
	if len(statuses) != 1 || statuses[0].State != gitprovider.StatusSuccess {
		t.Fatalf("statuses = %+v", statuses)
	}
}

// The link is on the commit only for a private repository, or on the Admin's opt-in.
func TestPreviewBuild_TheLinkIsOnTheCommitOnlyForPrivateReposOrOnOptIn(t *testing.T) {
	bed, _ := prBed(t, PreviewModePullRequests)
	openedBuild(t, bed, 31)
	bed.runAll()
	if link := bed.provider.postedStatuses()[0].TargetURL; link != "" {
		t.Errorf("a public repository's commit carries the link %q", link)
	}
	bed2, _ := prBed(t, PreviewModePullRequests)
	_ = bed2.store.SaveAppPreviewAccess(context.Background(), testProject, testApp, PreviewAccess{PublicLinks: true})
	openedBuild(t, bed2, 32)
	bed2.runAll()
	if link := bed2.provider.postedStatuses()[0].TargetURL; link != "https://pv--abc-a.apps.test" {
		t.Errorf("with public links the status link is %q", link)
	}
}

func TestPreviewBuild_AFailedPublishRecordsTheFailureWithoutRunnerWords(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	bed.publisher.err = &BuildFailure{Kind: FailBuild, Err: errors.New("secret-runner-text")}
	openedBuild(t, bed, 33)
	bed.runAll()
	if previews.failed["pv-id-1"] == "" {
		t.Fatalf("the failed preview was not recorded: %v", previews.failed)
	}
	statuses := bed.provider.postedStatuses()
	if len(statuses) != 1 || statuses[0].State != gitprovider.StatusFailure || strings.Contains(statuses[0].Description, "secret-runner-text") {
		t.Fatalf("statuses = %+v", statuses)
	}
}

func TestPreviewBuild_NeverGetsProjectSecretsUnlessTheAdminOptedIn(t *testing.T) {
	bed, _ := prBed(t, PreviewModePullRequests)
	bed.store.visible = []string{"API_KEY"}
	openedBuild(t, bed, 34)
	bed.runAll()
	if secrets := bed.apps.started()[0].Secrets; len(secrets) != 0 {
		t.Fatalf("a preview build got secrets without the opt-in: %v", secrets)
	}
	bed2, _ := prBed(t, PreviewModePullRequests)
	bed2.store.visible = []string{"API_KEY"}
	_ = bed2.store.SaveAppPreviewAccess(context.Background(), testProject, testApp, PreviewAccess{Secrets: true})
	openedBuild(t, bed2, 35)
	bed2.runAll()
	if secrets := bed2.apps.started()[0].Secrets; secrets["API_KEY"] == "" {
		t.Fatalf("the opted-in preview build got no secret: %v", secrets)
	}
}

func TestPreviewBuild_ModeTurnedOffWhileQueuedStopsIt(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	openedBuild(t, bed, 36)
	if err := bed.store.SaveAppPreviewMode(context.Background(), testProject, testApp, PreviewModeOff); err != nil {
		t.Fatal(err)
	}
	bed.runAll()
	if len(bed.apps.started()) != 0 || len(bed.publisher.published) != 0 {
		t.Fatalf("a preview built after previews were turned off: %d starts, %d publishes", len(bed.apps.started()), len(bed.publisher.published))
	}
	if previews.failed["pv-id-1"] == "" {
		t.Error("the stopped preview was not recorded as failed")
	}
}

func TestPreviewBuild_FlagTurnedOffWhileQueuedStopsIt(t *testing.T) {
	bed, _ := prBed(t, PreviewModePullRequests)
	openedBuild(t, bed, 37)
	bed.service.apps.Flags = features.NewStatic(features.AppGitBuilds)
	bed.runAll()
	if len(bed.apps.started()) != 0 || len(bed.publisher.published) != 0 {
		t.Fatalf("a preview built with the flag off: %d starts", len(bed.apps.started()))
	}
}

func TestPreviewBuild_SecretsWithdrawnWhileQueuedAreNotGiven(t *testing.T) {
	bed, _ := prBed(t, PreviewModePullRequests)
	bed.store.visible = []string{"API_KEY"}
	if err := bed.store.SaveAppPreviewAccess(context.Background(), testProject, testApp, PreviewAccess{Secrets: true}); err != nil {
		t.Fatal(err)
	}
	openedBuild(t, bed, 38)
	if err := bed.store.SaveAppPreviewAccess(context.Background(), testProject, testApp, PreviewAccess{}); err != nil {
		t.Fatal(err)
	}
	bed.runAll()
	started := bed.apps.started()
	if len(started) != 1 || len(started[0].Secrets) != 0 {
		t.Fatalf("a build queued before the opt-in was withdrawn still got secrets: %+v", started)
	}
}

func TestPreviewBuild_ModeTurnedOffWhileItRunsIsNotDeployed(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	bed.apps.onStart = func() {
		_ = bed.store.SaveAppPreviewMode(context.Background(), testProject, testApp, PreviewModeOff)
	}
	openedBuild(t, bed, 39)
	bed.runAll()
	if len(bed.publisher.published) != 0 {
		t.Fatalf("a preview deployed after previews were turned off mid-build: %d publishes", len(bed.publisher.published))
	}
	if previews.failed["pv-id-1"] == "" {
		t.Error("the stopped preview was not recorded as failed")
	}
}

// A fork's build must carry that fact, so the run-time checks that read it can still refuse it.
func TestQueueAppPreview_RecordsThatABuildCameFromAFork(t *testing.T) {
	bed, _ := prBed(t, PreviewModePullRequests)
	connection := bed.connectApp(AppSettings{})
	bed.pullRequestEvent(gitprovider.PullRequestOpened, 40, "d-fork-flag")
	if _, err := bed.service.queueAppPreview(context.Background(), connection, bed.provider.event.PullRequest, "d-fork-flag", true); err != nil {
		t.Fatal(err)
	}
	builds := bed.store.queuedOf(KindApp)
	if len(builds) == 0 || builds[len(builds)-1].Preview == nil || !builds[len(builds)-1].Preview.FromFork {
		t.Fatalf("builds = %+v", builds)
	}
}

// A delivery already queued for this app is not opened again, whatever the other targets of the event did.
func TestQueueAppPreview_ADeliveryAlreadyQueuedOpensNothing(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	connection := bed.connectApp(AppSettings{})
	bed.pullRequestEvent(gitprovider.PullRequestOpened, 41, "d-queued-once")
	pr := bed.provider.event.PullRequest
	if created, err := bed.service.queueAppPreview(context.Background(), connection, pr, "d-queued-once", false); err != nil || !created {
		t.Fatalf("first: %v, %v", created, err)
	}
	if created, err := bed.service.queueAppPreview(context.Background(), connection, pr, "d-queued-once", false); err != nil || created {
		t.Fatalf("second: %v, %v", created, err)
	}
	if len(previews.opened) != 1 {
		t.Fatalf("the preview was opened %d times", len(previews.opened))
	}
}

// A project that is suspended or going away opens no preview, and a push is not retried for it: nothing is queued, nothing recorded.
func TestAppGone_AProjectThatIsNotServingIsNothingToRetry(t *testing.T) {
	for name, err := range map[string]error{
		"the project is not serving": fmt.Errorf("open: %w", apppreviews.ErrProjectNotServing),
		"the app is gone":            apphost.ErrAppNotFound,
	} {
		if !appGone(err) {
			t.Errorf("%s: a late push would be retried or recorded as a failure", name)
		}
	}
	if appGone(errors.New("db down")) {
		t.Error("a database error is not a gone app")
	}
}

// A preview takes the project's API access only when an Admin opted in, and a fork never does.
func TestPreviewBuild_APIAccessFollowsTheOptInAndIsWithdrawnWithoutIt(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	openedBuild(t, bed, 40)
	bed.runAll()
	if allowed, asked := previews.apiAccess["pv-id-1"]; !asked || allowed {
		t.Fatalf("with no opt-in the build asked %v (asked %v), want to release", allowed, asked)
	}
	bed2, previews2 := prBed(t, PreviewModePullRequests)
	_ = bed2.store.SaveAppPreviewAccess(context.Background(), testProject, testApp, PreviewAccess{APIAccess: true})
	openedBuild(t, bed2, 41)
	bed2.runAll()
	if !previews2.apiAccess["pv-id-1"] {
		t.Fatalf("an opted-in preview was not given API access: %v", previews2.apiAccess)
	}
}

func TestPreviewBuild_AFailedBuildNeverTakesAPIAccess(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	_ = bed.store.SaveAppPreviewAccess(context.Background(), testProject, testApp, PreviewAccess{APIAccess: true})
	bed.publisher.err = errors.New("push to the registry failed")
	openedBuild(t, bed, 42)
	bed.runAll()
	if previews.apiAccess["pv-id-1"] {
		t.Fatal("a preview that did not deploy was given API access")
	}
}

func TestSetAppPreviewAccess_SwitchingAPIAccessOffTakesItFromThePreviewsAtOnce(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	ctx := context.Background()
	if _, err := bed.service.SetAppPreviewAccess(ctx, testProject, testApp, PreviewAccess{APIAccess: true}); err != nil {
		t.Fatal(err)
	}
	if previews.withdrawn != 0 {
		t.Fatalf("withdrew %d times while turning it on", previews.withdrawn)
	}
	if _, err := bed.service.SetAppPreviewAccess(ctx, testProject, testApp, PreviewAccess{PublicLinks: true}); err != nil {
		t.Fatal(err)
	}
	if previews.withdrawn != 1 {
		t.Fatalf("withdrew %d times, want 1", previews.withdrawn)
	}
}

func TestSetAppPreviewAccess_AWithdrawalThatFailsIsTold(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	previews.allowErr = errors.New("cors store down")
	if _, err := bed.service.SetAppPreviewAccess(context.Background(), testProject, testApp, PreviewAccess{}); err == nil {
		t.Fatal("API access that could not be withdrawn reported success")
	}
}

// Disconnecting stops what a connection made: its previews and their hidden apps go with it.
func TestDisconnectApp_RemovesEveryPreviewOfTheApp(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	if err := bed.service.DisconnectApp(context.Background(), testProject, testApp); err != nil {
		t.Fatal(err)
	}
	if len(previews.removedAll) == 0 || previews.removedAll[0] != testApp {
		t.Fatalf("previews removed for %v", previews.removedAll)
	}
	if conn, _ := bed.store.GetAppConnection(context.Background(), testProject, testApp); conn != nil {
		t.Fatal("the connection stayed")
	}
}

func TestDisconnectApp_AnUnremovablePreviewKeepsTheConnectionSoItCanBeRetried(t *testing.T) {
	bed, previews := prBed(t, PreviewModePullRequests)
	previews.removeErr = errors.New("cluster unreachable")
	if err := bed.service.DisconnectApp(context.Background(), testProject, testApp); err == nil {
		t.Fatal("a disconnect that left previews running reported success")
	}
	if conn, _ := bed.store.GetAppConnection(context.Background(), testProject, testApp); conn == nil {
		t.Fatal("the connection went while a preview stayed: a retry would find nothing to disconnect")
	}
}
