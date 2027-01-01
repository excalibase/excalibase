package service

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

type fakeAppStoreForDeploy struct {
	mu     sync.Mutex
	apps   map[string]*apphost.App
	getErr error
	// deploys, when set, is superseded by Transition the way the real store does.
	deploys       *fakeDeployStore
	transitionErr error
	deleteErr     error
	transitions   []string
	// recordErr and leaveErr fail the two writes of a deletion's record.
	recordErr, leaveErr, listErr error
}

func newFakeAppStoreForDeploy(app *apphost.App) *fakeAppStoreForDeploy {
	return &fakeAppStoreForDeploy{apps: map[string]*apphost.App{app.ProjectID + "/" + app.ID: app}}
}

func (f *fakeAppStoreForDeploy) Create(*apphost.App, int) error { return errors.New("not used") }

func (f *fakeAppStoreForDeploy) Get(projectID, id string) (*apphost.App, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErr != nil {
		return nil, f.getErr
	}
	app, ok := f.apps[projectID+"/"+id]
	if !ok {
		return nil, nil
	}
	copied := *app
	return &copied, nil
}

func (f *fakeAppStoreForDeploy) ListOwn(projectID string) ([]*apphost.App, error) {
	all, err := f.List(projectID)
	if err != nil {
		return nil, err
	}
	own := all[:0]
	for _, app := range all {
		if app.PreviewOf == "" {
			own = append(own, app)
		}
	}
	return own, nil
}

func (f *fakeAppStoreForDeploy) List(projectID string) ([]*apphost.App, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := []*apphost.App{}
	for _, app := range f.apps {
		if app.ProjectID == projectID {
			copied := *app
			out = append(out, &copied)
		}
	}
	return out, nil
}
func (f *fakeAppStoreForDeploy) Update(app *apphost.App, expectedVersion int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	stored, ok := f.apps[app.ProjectID+"/"+app.ID]
	if !ok {
		return apphost.ErrAppNotFound
	}
	if stored.Version != expectedVersion {
		return apphost.ErrAppVersionConflict
	}
	copied := *app
	copied.Version = expectedVersion + 1
	// As the store's contract says: an update never moves the status.
	copied.Status = stored.Status
	f.apps[app.ProjectID+"/"+app.ID] = &copied
	app.Version = copied.Version
	return nil
}

func (f *fakeAppStoreForDeploy) Transition(projectID, id string, from []string, to string) (*apphost.App, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.transitionErr != nil {
		return nil, f.transitionErr
	}
	app, ok := f.apps[projectID+"/"+id]
	if !ok {
		return nil, apphost.ErrAppNotFound
	}
	if !slices.Contains(from, app.Status) {
		return nil, fmt.Errorf("%w: it is %s", apphost.ErrAppStatusConflict, app.Status)
	}
	app.Status = to
	f.transitions = append(f.transitions, to)
	if f.deploys != nil {
		f.deploys.endUnfinished(id, to)
	}
	copied := *app
	return &copied, nil
}

func (f *fakeAppStoreForDeploy) Resumed(projectID, id, serving string) (*apphost.App, error) {
	app, err := f.Transition(projectID, id, []string{apphost.StatusResuming}, apphost.StatusRunning)
	if err == nil && f.deploys != nil {
		f.deploys.recordServing(serving)
	}
	return app, err
}

func (f *fakeDeployStore) recordServing(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, d := range f.deploys {
		if d.ID == id {
			d.Status, d.Spec.EndedBy, d.FailureReason = apphost.DeployStatusSucceeded, "", ""
		}
	}
}

func (f *fakeAppStoreForDeploy) Stop(projectID, id string, from []string, by apphost.StoppedBy) (*apphost.App, error) {
	f.mu.Lock()
	app := f.apps[projectID+"/"+id]
	if app != nil && app.Status == apphost.StatusStopped && by == apphost.StopByOwner {
		app.StoppedBy = by
		copied := *app
		f.mu.Unlock()
		return &copied, nil
	}
	f.mu.Unlock()
	stopped, err := f.Transition(projectID, id, from, apphost.StatusPausing)
	if err == nil {
		f.mu.Lock()
		f.apps[projectID+"/"+id].StoppedBy = by
		f.mu.Unlock()
	}
	return stopped, err
}

func (f *fakeAppStoreForDeploy) Delete(projectID, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteErr != nil {
		return f.deleteErr
	}
	app, ok := f.apps[projectID+"/"+id]
	if !ok {
		return apphost.ErrAppNotFound
	}
	if app.Status != apphost.StatusDeleting {
		return apphost.ErrAppStatusConflict
	}
	delete(f.apps, projectID+"/"+id)
	return nil
}

func (f *fakeAppStoreForDeploy) RecordLifecycleFailure(projectID, id string, failure *apphost.LifecycleFailure) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	app, ok := f.apps[projectID+"/"+id]
	if !ok {
		return apphost.ErrAppNotFound
	}
	app.LifecycleFailure = failure
	return nil
}

func (f *fakeAppStoreForDeploy) RecordSuspension(projectID, id string, suspension *apphost.Suspension) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	app, ok := f.apps[projectID+"/"+id]
	if !ok {
		return apphost.ErrAppNotFound
	}
	app.Suspension = suspension
	return nil
}

func (f *fakeAppStoreForDeploy) RecordStoppedByDeletion(projectID, id string, stopped bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	app, ok := f.apps[projectID+"/"+id]
	if !ok {
		return apphost.ErrAppNotFound
	}
	if f.recordErr != nil {
		return f.recordErr
	}
	app.StoppedByDeletion, app.LeftForOwner = stopped, false
	return nil
}

func (f *fakeAppStoreForDeploy) LeaveStoppedForOwner(projectID, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	app, ok := f.apps[projectID+"/"+id]
	if !ok {
		return apphost.ErrAppNotFound
	}
	if f.leaveErr != nil {
		return f.leaveErr
	}
	app.LeftForOwner = app.StoppedByDeletion
	return nil
}

func (f *fakeAppStoreForDeploy) KeepStopped(projectID, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.recordErr != nil {
		return f.recordErr
	}
	app, ok := f.apps[projectID+"/"+id]
	if !ok || app.Status != apphost.StatusStopped {
		return nil
	}
	app.StoppedByDeletion, app.LeftForOwner, app.StoppedBy = false, false, apphost.StopByOwner
	return nil
}

func (f *fakeAppStoreForDeploy) statusOf(projectID, id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if app, ok := f.apps[projectID+"/"+id]; ok {
		return app.Status
	}
	return ""
}

func (f *fakeDeployStore) supersedeUnfinished(appID string) { f.endUnfinished(appID, "") }

func (f *fakeDeployStore) endUnfinished(appID, appStatus string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, d := range f.deploys {
		if d.AppID == appID && (d.Status == apphost.DeployStatusPending || d.Status == apphost.DeployStatusRolling) {
			d.Status = apphost.DeployStatusSuperseded
			if appStatus == apphost.StatusPausing {
				d.Status, d.Spec.EndedBy = apphost.DeployStatusAborted, apphost.EndedByPause
			}
		}
	}
}

type fakeDeployStore struct {
	mu        sync.Mutex
	deploys   []*apphost.Deploy
	createErr error
	listErr   error
	updateErr error
	getErr    error
	// appStatus is what Finish recorded for each app, keyed by app id.
	appStatus map[string]string
	// appTier is what RecordResize recorded for each app, keyed by app id.
	appTier   map[string]domain.TierType
	recordErr error
	switchErr error
	admitErr  error
	admitted  int
	// appStore, when set, is the app record a switch follows; switchWrites counts the switches written.
	appStore     *fakeAppStoreForDeploy
	switchWrites int
	// claims is who watches each unfinished deploy, until when; now is the store's clock.
	claims   map[string]fakeClaim
	now      func() time.Time
	claimErr error
	// lastClaimOK is when a claim or renewal last succeeded.
	lastClaimOK time.Time
	// releaseFailures is how many releases fail before one is accepted; released counts the accepted ones.
	releaseFailures int
	// onStatus, when set, runs as each status is written, before it lands; statusErr fails the writes of one status.
	onStatus  func(id, status string)
	statusErr map[string]error
	// finishCanaryErr fails FinishCanary with nothing written.
	finishCanaryErr error
	// reportErr fails UpdateReport with nothing written.
	reportErr error
}

type fakeClaim struct {
	owner string
	until time.Time
}

func (f *fakeDeployStore) clock() time.Time {
	if f.now != nil {
		return f.now()
	}
	return time.Now()
}

func (f *fakeDeployStore) ClaimWatch(id, owner string, lease time.Duration) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.claimErr != nil {
		return false, f.claimErr
	}
	for _, d := range f.deploys {
		if d.ID != id || (d.Status != apphost.DeployStatusPending && d.Status != apphost.DeployStatusRolling) {
			continue
		}
		held, ok := f.claims[id]
		if ok && held.owner != "" && held.owner != owner && held.until.After(f.clock()) {
			return false, nil
		}
		f.claims[id] = fakeClaim{owner: owner, until: f.clock().Add(lease)}
		f.lastClaimOK = time.Now()
		return true, nil
	}
	return false, nil
}

func (f *fakeDeployStore) ReleaseWatch(id, owner string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.releaseFailures > 0 {
		f.releaseFailures--
		return errClaimDown
	}
	if held, ok := f.claims[id]; ok && held.owner == owner {
		f.claims[id] = fakeClaim{} // released: claimed once, free now
	}
	return nil
}

func (f *fakeDeployStore) failNextReleases(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.releaseFailures = n
}

func (f *fakeDeployStore) setClaimErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claimErr = err
}

func (f *fakeDeployStore) lastClaimSucceededAt() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastClaimOK
}

// claimedBy is who holds the live claim on a deploy, or "".
func (f *fakeDeployStore) claimedBy(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if held, ok := f.claims[id]; ok && held.until.After(f.clock()) {
		return held.owner
	}
	return ""
}

// holder is the owner recorded on a deploy even after its lease lapsed; "" once it was released.
func (f *fakeDeployStore) holder(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.claims[id].owner
}

// takeOver hands the deploy to another owner, as a replica that found the lease lapsed would.
func (f *fakeDeployStore) takeOver(id, owner string, lease time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claims[id] = fakeClaim{owner: owner, until: f.clock().Add(lease)}
}

func (f *fakeDeployStore) RecordResize(resize *apphost.Deploy) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.recordErr != nil {
		return f.recordErr
	}
	revision := 0
	for _, d := range f.deploys {
		if d.AppID == resize.AppID {
			revision = max(revision, d.Revision)
		}
	}
	resize.Revision = revision + 1
	stored := *resize
	f.deploys = append(f.deploys, &stored)
	f.appTier[resize.AppID] = resize.Config.Tier
	return nil
}

// AdmitSwitch refuses with admitErr, writing nothing; admitted counts the questions asked.
func (f *fakeDeployStore) AdmitSwitch(*apphost.App) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.admitted++
	return f.admitErr
}

// RecordSwitch writes the entry, the retired report and the app together, or none of them; switchErr makes it fail.
func (f *fakeDeployStore) RecordSwitch(record apphost.SwitchRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.switchErr != nil {
		return f.switchErr
	}
	if f.appStore != nil {
		if err := f.appStore.Update(record.App, record.ExpectedVersion); err != nil {
			return err
		}
	}
	revision := 0
	for _, d := range f.deploys {
		if d.AppID == record.Entry.AppID {
			revision = max(revision, d.Revision)
		}
		if d.ID == record.RetiredID && record.RetiredReport != nil {
			d.Spec.Report = record.RetiredReport
		}
	}
	record.Entry.Revision = revision + 1
	stored := *record.Entry
	f.deploys = append(f.deploys, &stored)
	f.switchWrites++
	return nil
}

func (f *fakeDeployStore) appTierOf(appID string) domain.TierType {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.appTier[appID]
}

func (f *fakeDeployStore) finishSeeded(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, d := range f.deploys {
		if d.ID == id {
			d.Status = apphost.DeployStatusSucceeded
		}
	}
}

func newFakeDeployStore() *fakeDeployStore {
	return &fakeDeployStore{appStatus: map[string]string{}, appTier: map[string]domain.TierType{}, claims: map[string]fakeClaim{}}
}

func (f *fakeDeployStore) Create(deploy *apphost.Deploy) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return f.createErr
	}
	revision := 0
	for _, d := range f.deploys {
		if d.AppID != deploy.AppID {
			continue
		}
		if d.Status == apphost.DeployStatusPending || d.Status == apphost.DeployStatusRolling {
			d.Status = apphost.DeployStatusSuperseded
		}
		if d.Status == apphost.DeployStatusCanary {
			now := f.clock()
			d.Status, d.FinishedAt = apphost.DeployStatusAborted, &now
		}
		if d.Revision > revision {
			revision = d.Revision
		}
	}
	deploy.Revision = revision + 1
	stored := *deploy
	f.deploys = append(f.deploys, &stored)
	return nil
}

func (f *fakeDeployStore) UpdateStatus(id, status, failureReason string, finishedAt *time.Time) error {
	if f.onStatus != nil {
		f.onStatus(id, status)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.updateErr != nil {
		return f.updateErr
	}
	if err := f.statusErr[status]; err != nil {
		return err
	}
	for _, d := range f.deploys {
		if d.ID != id {
			continue
		}
		if d.Status != apphost.DeployStatusPending && d.Status != apphost.DeployStatusRolling {
			return nil
		}
		d.Status = status
		d.FailureReason = failureReason
		d.FinishedAt = finishedAt
		return nil
	}
	return nil
}

func (f *fakeDeployStore) Finish(id, status, failureReason string, finishedAt time.Time, appStatus string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.updateErr != nil {
		return f.updateErr
	}
	for _, d := range f.deploys {
		if d.ID != id || (d.Status != apphost.DeployStatusPending && d.Status != apphost.DeployStatusRolling) {
			continue
		}
		d.Status, d.FailureReason, d.FinishedAt = status, failureReason, &finishedAt
		if appStatus != "" {
			f.appStatus[d.AppID] = appStatus
		}
	}
	return nil
}

func (f *fakeDeployStore) FinishCanary(id, status, failureReason string, finishedAt time.Time, appStatus string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.updateErr != nil {
		return false, f.updateErr
	}
	if f.finishCanaryErr != nil {
		return false, f.finishCanaryErr
	}
	for _, d := range f.deploys {
		if d.ID != id || d.Status != apphost.DeployStatusCanary {
			continue
		}
		d.Status, d.FailureReason, d.FinishedAt = status, failureReason, &finishedAt
		if appStatus != "" {
			f.appStatus[d.AppID] = appStatus
		}
		return true, nil
	}
	return false, nil
}

func (f *fakeDeployStore) UpdateReport(id string, report *apphost.DeployReport) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reportErr != nil {
		return f.reportErr
	}
	for _, d := range f.deploys {
		if d.ID == id {
			copied := *report
			d.Spec.Report = &copied
		}
	}
	return nil
}

func (f *fakeDeployStore) ListCanaries() ([]*apphost.Deploy, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := make([]*apphost.Deploy, 0)
	for _, d := range f.deploys {
		if d.Status == apphost.DeployStatusCanary {
			copied := *d
			out = append(out, &copied)
		}
	}
	return out, nil
}

func (f *fakeDeployStore) ListUnfinished() ([]*apphost.Deploy, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := make([]*apphost.Deploy, 0)
	for _, d := range f.deploys {
		if d.Status == apphost.DeployStatusPending || d.Status == apphost.DeployStatusRolling {
			copied := *d
			_, copied.Claimed = f.claims[d.ID]
			out = append(out, &copied)
		}
	}
	return out, nil
}

func (f *fakeDeployStore) appStatusRecorded(appID string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	status, ok := f.appStatus[appID]
	return status, ok
}

func (f *fakeDeployStore) appStatusOf(appID string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.appStatus[appID]
}

func (f *fakeDeployStore) ListByApp(projectID, appID string, limit int) ([]*apphost.Deploy, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := make([]*apphost.Deploy, 0)
	for i := len(f.deploys) - 1; i >= 0; i-- {
		d := f.deploys[i]
		if d.ProjectID == projectID && d.AppID == appID {
			copied := *d
			out = append(out, &copied)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (f *fakeDeployStore) GetLatest(projectID, appID string) (*apphost.Deploy, error) {
	deploys, err := f.ListByApp(projectID, appID, 1)
	if err != nil || len(deploys) == 0 {
		return nil, err
	}
	return deploys[0], nil
}

func (f *fakeDeployStore) HasDeployedURL(projectID, appID, url string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.ContainsFunc(f.deploys, func(d *apphost.Deploy) bool {
		return d.ProjectID == projectID && d.AppID == appID && d.Spec.URL == url
	}), f.listErr
}

func (f *fakeDeployStore) RanUnderOtherName(projectID, appID, name string) (bool, error) {
	deploys, err := f.ListByApp(projectID, appID, 0)
	for _, deploy := range deploys {
		if deploy.Spec.AppName != name {
			return true, err
		}
		if deploy.Status == apphost.DeployStatusSucceeded {
			break
		}
	}
	return false, err
}

func (f *fakeDeployStore) GetLastSucceeded(projectID, appID string) (*apphost.Deploy, error) {
	deploys, err := f.ListByApp(projectID, appID, 0)
	if err != nil {
		return nil, err
	}
	for _, deploy := range deploys {
		if deploy.Status == apphost.DeployStatusSucceeded {
			return deploy, nil
		}
	}
	return nil, nil
}

func (f *fakeDeployStore) Get(projectID, appID, id string) (*apphost.Deploy, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErr != nil {
		return nil, f.getErr
	}
	for _, d := range f.deploys {
		if d.ID == id && d.AppID == appID && d.ProjectID == projectID {
			copied := *d
			return &copied, nil
		}
	}
	return nil, nil
}

func (f *fakeDeployStore) getByID(id string) *apphost.Deploy {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, d := range f.deploys {
		if d.ID == id {
			copied := *d
			return &copied
		}
	}
	return nil
}

func waitForDeployStatus(t *testing.T, store *fakeDeployStore, id, want string) *apphost.Deploy {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		d := store.getByID(id)
		if d != nil && d.Status == want {
			return d
		}
		if time.Now().After(deadline) {
			t.Fatalf("deploy %s did not reach status %q in time (last: %+v)", id, want, d)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
