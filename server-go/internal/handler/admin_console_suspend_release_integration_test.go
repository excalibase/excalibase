//go:build integration

package handler

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/service"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

func (c *copyCluster) RestartFunctionRuntime(ctx context.Context, namespace string) error {
	if hook := c.onRestart; hook != nil {
		c.onRestart = nil
		hook()
	}
	return c.MockClient.RestartFunctionRuntime(ctx, namespace)
}

func (c *copyCluster) ResumeAppWorkload(ctx context.Context, namespace, appID, appName string, tier domain.TierType, timeout time.Duration) error {
	if c.missing[appID] {
		return k8s.ErrAppNotDeployed
	}
	if hook := c.onResume; hook != nil {
		c.onResume = nil
		up := make(chan struct{})
		go func() { hook(); close(up) }()
		select {
		case <-up:
		case <-time.After(timeout):
			return k8s.ErrAppRollout
		}
	}
	if err := c.MockClient.ResumeAppWorkload(ctx, namespace, appID, appName, tier, timeout); err != nil {
		return err
	}
	c.set(copyNames[appID], 1)
	return nil
}

// openSites and openPort stand for the router and the database Service: open until taken down.
type openSites struct {
	mu   sync.Mutex
	shut bool
	// onRoute runs once, before the sites are served again.
	onRoute func()
	// stopErr fails the closing.
	stopErr error
}

func (s *openSites) failUnroute(err error) { s.mu.Lock(); defer s.mu.Unlock(); s.stopErr = err }

func (s *openSites) set(shut bool) { s.mu.Lock(); defer s.mu.Unlock(); s.shut = shut }
func (s *openSites) isShut() bool  { s.mu.Lock(); defer s.mu.Unlock(); return s.shut }
func (s *openSites) UnrouteProjectSites(context.Context, string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopErr == nil {
		s.shut = true
	}
	return s.stopErr
}
func (s *openSites) RouteProjectSites(context.Context, string) error {
	if hook := s.onRoute; hook != nil {
		s.onRoute = nil
		hook()
	}
	s.set(false)
	return nil
}

type openPort struct {
	openSites
	publishErr error
}

func (p *openPort) failPublish(err error) { p.mu.Lock(); defer p.mu.Unlock(); p.publishErr = err }

func (p *openPort) Withdraw(context.Context, *domain.DatabaseInstance) error {
	p.set(true)
	return nil
}
func (p *openPort) Publish(context.Context, *domain.DatabaseInstance) error {
	if hook := p.onRoute; hook != nil {
		p.onRoute = nil
		hook()
	}
	p.mu.Lock()
	err := p.publishErr
	p.mu.Unlock()
	if err != nil {
		return err
	}
	p.set(false)
	return nil
}
func (p *openPort) Release(context.Context, *domain.DatabaseInstance) error { return nil }

// stopHooks run once around the named stop: hang before it reaches anything, after once it closed.
type stopHooks struct {
	mu          sync.Mutex
	hang, after map[string]func()
	// made lists the stops the suspensions asked for.
	made []string
}

func (h *stopHooks) stop(name string) {
	h.mu.Lock()
	h.made = append(h.made, name)
	h.mu.Unlock()
	h.run(h.hang, name)
}

func (h *stopHooks) run(hooks map[string]func(), name string) {
	h.mu.Lock()
	hook := hooks[name]
	delete(hooks, name)
	h.mu.Unlock()
	if hook != nil {
		hook()
	}
}

type hookedApps struct {
	adminconsole.AppControl
	hooks *stopHooks
}

func (a hookedApps) StopApp(ctx context.Context, projectID, appID string) (*apphost.App, error) {
	a.hooks.stop(copyNames[appID])
	app, err := a.AppControl.StopApp(ctx, projectID, appID)
	a.hooks.run(a.hooks.after, copyNames[appID])
	return app, err
}

type hookedStep struct {
	adminconsole.ServingStep
	hooks *stopHooks
}

func (s hookedStep) Stop(ctx context.Context, projectID string) error {
	s.hooks.stop(s.Name())
	err := s.ServingStep.Stop(ctx, projectID)
	s.hooks.run(s.hooks.after, s.Name())
	return err
}

type hookedStore struct {
	*pgstore.AdminConsole
	beforeList, audit func()
	// beforeForget runs once, after an app was started and before its row is dropped.
	beforeForget func()
	// rowsErr fails the read of the apps a release starts again.
	rowsErr error
	// findErr fails the read of whether the account is suspended.
	findErr error
	// recordErr fails the write of the apps to start again.
	recordErr error
}

func (s *hookedStore) RecordSuspendedApps(ctx context.Context, userID string, apps []adminconsole.SuspendedApp) error {
	if s.recordErr != nil {
		return s.recordErr
	}
	return s.AdminConsole.RecordSuspendedApps(ctx, userID, apps)
}

func (s *hookedStore) ForgetSuspendedApp(ctx context.Context, userID, projectID, appID string) error {
	if hook := s.beforeForget; hook != nil {
		s.beforeForget = nil
		hook()
	}
	return s.AdminConsole.ForgetSuspendedApp(ctx, userID, projectID, appID)
}

func (s *hookedStore) FindUser(ctx context.Context, userID string) (*adminconsole.UserRef, error) {
	if s.findErr != nil {
		return nil, s.findErr
	}
	return s.AdminConsole.FindUser(ctx, userID)
}

func (s *hookedStore) SuspendedApps(ctx context.Context, userID string) ([]adminconsole.SuspendedApp, error) {
	if s.rowsErr != nil {
		return nil, s.rowsErr
	}
	return s.AdminConsole.SuspendedApps(ctx, userID)
}

func (s *hookedStore) OwnedApps(ctx context.Context, userID string) ([]adminconsole.OwnedApp, error) {
	if hook := s.beforeList; hook != nil {
		s.beforeList = nil
		hook()
	}
	return s.AdminConsole.OwnedApps(ctx, userID)
}

type hookedAudit struct {
	adminconsole.AuditWriter
	store *hookedStore
}

func (a hookedAudit) LogAudit(ctx context.Context, entry *domain.AuditEntry) error {
	if hook := a.store.audit; hook != nil && entry.Action == adminconsole.AuditActionSuspend {
		a.store.audit = nil
		hook()
	}
	return a.AuditWriter.LogAudit(ctx, entry)
}

// releaseFixture is an account with two running apps, its sites, functions and database port all open.
type releaseFixture struct {
	*suspendDeployFixture
	sites  *openSites
	port   *openPort
	hooks  *stopHooks
	hstore *hookedStore
}

// stopOrder is the order the suspension makes its stops in.
var stopOrder = []string{"web", "api", "sites", "function runtime", "public database port"}

func newReleaseFixture(t *testing.T) *releaseFixture {
	t.Helper()
	base := newSuspendDeployFixture(t)
	// One project, so each stop is made once and a later one cannot hide what an earlier one did.
	if _, err := base.store.DB().Exec(`DELETE FROM database_instances WHERE project_id <> $1`, suspendedProject); err != nil {
		t.Fatalf("keep one project: %v", err)
	}
	base.addSecondApp()
	base.deploy(suspendedApp)
	base.deploy(secondSuspendedApp)
	base.finishRollouts()
	f := &releaseFixture{suspendDeployFixture: base, sites: &openSites{}, port: &openPort{},
		hooks: &stopHooks{hang: map[string]func(){}, after: map[string]func(){}}}
	console := pgstore.NewAdminConsole(f.store.DB())
	f.hstore = &hookedStore{AdminConsole: console}
	guard := orgguard.New(f.store, console.OwnerSuspendedOrgs).WithSuspendedUsers(console.SuspendedUsers)
	f.suspensions = adminconsole.NewSuspensionService(f.hstore, hookedApps{f.deploys, f.hooks}, hookedAudit{f.store, f.hstore})
	for _, step := range []adminconsole.ServingStep{
		service.NewSuspendedSites(f.sites, f.store, guard, nil),
		service.NewSuspendedWorkloads(f.deploys, f.store, guard, nil),
		service.NewSuspendedEndpoints(f.store, f.port, guard, service.NewInProcessOperationClaimer()),
	} {
		f.suspensions.AddServingSteps(hookedStep{step, f.hooks})
	}
	f.suspensions.UseQueue(f.store, "fixture")
	f.wantAllOpen()
	return f
}

func (f *releaseFixture) release() {
	result, err := f.suspensions.Unsuspend(context.Background(), adminconsole.Actor{ID: platformAdminID}, testAliceID, "appeal")
	if err != nil {
		f.t.Errorf("unsuspend: %v", err)
		return
	}
	if len(result.AppsFailed) != 0 || len(result.ServingFailed) != 0 {
		f.t.Logf("the release could not: apps %v, serving %v", result.AppsFailed, result.ServingFailed)
	}
}

func (f *releaseFixture) functionsShut() bool {
	last := func(prefix string) int {
		for i := len(f.cluster.Calls) - 1; i >= 0; i-- {
			if strings.HasPrefix(f.cluster.Calls[i], prefix) {
				return i
			}
		}
		return -1
	}
	return last("WithdrawProjectWorkloads:") > last("RestartFunctionRuntime:")
}

func (f *releaseFixture) wantAllOpen() {
	f.t.Helper()
	for _, appID := range []string{suspendedApp, secondSuspendedApp} {
		if got := f.app(appID).Status; got != apphost.StatusRunning {
			f.t.Errorf("app %s = %s on a released account, want %s", appID, got, apphost.StatusRunning)
		}
	}
	if got := f.cluster.running(); got != 2 {
		f.t.Errorf("%d copies run on a released account, want 2", got)
	}
	if f.sites.isShut() || f.port.isShut() || f.functionsShut() {
		f.t.Errorf("closed on a released account: sites %v, functions %v, database port %v", f.sites.isShut(), f.functionsShut(), f.port.isShut())
	}
}

func (f *releaseFixture) wantAllClosed() {
	f.t.Helper()
	f.wantNothingRuns(suspendedApp, secondSuspendedApp)
	if !f.sites.isShut() || !f.port.isShut() || !f.functionsShut() {
		f.t.Errorf("open on a suspended account: sites %v, functions %v, database port %v", !f.sites.isShut(), !f.functionsShut(), !f.port.isShut())
	}
}

// wantMade checks that a released account is asked for no stop beyond these.
func (f *releaseFixture) wantMade(stops []string) {
	f.t.Helper()
	if !slices.Equal(f.hooks.made, stops) {
		f.t.Errorf("stops made %v, want %v and nothing after the release", f.hooks.made, stops)
	}
}

// named is every stop the answer lists as not made because of the release.
func named(result *adminconsole.Result) []string {
	out := []string{}
	for _, failed := range result.AppsFailed {
		if strings.Contains(failed.Reason, "released") {
			out = append(out, failed.AppName)
		}
	}
	for _, failed := range result.ServingFailed {
		if strings.Contains(failed.Reason, "released") {
			out = append(out, failed.Step)
		}
	}
	return out
}

func (f *releaseFixture) wantNamed(result *adminconsole.Result, stops []string) {
	f.t.Helper()
	got := named(result)
	for _, stop := range stops {
		if !slices.Contains(got, stop) {
			f.t.Errorf("the answer names %v as not stopped because of the release, want %s too (%+v)", got, stop, result)
		}
	}
}

func TestSuspendRelease_BeforeTheFirstStopNothingIsStopped(t *testing.T) {
	for name, hook := range map[string]func(f *releaseFixture){
		"apps already listed": func(f *releaseFixture) { f.hstore.audit = f.release },
		"apps not yet listed": func(f *releaseFixture) { f.hstore.beforeList = f.release },
	} {
		t.Run(name, func(t *testing.T) {
			f := newReleaseFixture(t)
			hook(f)

			result := f.suspend()

			f.wantAllOpen()
			f.wantNamed(result, stopOrder)
			f.wantMade(nil)
			owed := f.owedAfterTheQuietTime()
			if len(result.AppsStopped) != 0 || owed != 0 {
				t.Errorf("stopped %v, %d apps recorded to start again, want none", result.AppsStopped, owed)
			}
		})
	}
}

func TestSuspendRelease_BetweenTwoStopsNothingMoreIsStopped(t *testing.T) {
	for i, last := range stopOrder[:len(stopOrder)-1] {
		t.Run("after "+last, func(t *testing.T) {
			f := newReleaseFixture(t)
			f.hooks.after[last] = f.release

			result := f.suspend()

			f.wantAllOpen()
			f.wantNamed(result, stopOrder[i+1:])
			f.wantMade(stopOrder[:i+1])
			owed := f.owedAfterTheQuietTime()
			if owed != 0 {
				t.Errorf("%d apps still recorded to start again, want none", owed)
			}
		})
	}
}

// The stop reaches the cluster, the router or the database only after the release has ended.
func TestSuspendRelease_WhatAHangingStopClosesAfterwardsIsOpenedAgain(t *testing.T) {
	for i, hanging := range stopOrder {
		t.Run(hanging, func(t *testing.T) {
			f := newReleaseFixture(t)
			f.hooks.hang[hanging] = f.release

			result := f.suspend()

			f.wantAllOpen()
			f.wantNamed(result, stopOrder[i:])
			f.wantMade(stopOrder[:i+1])
			owed := f.owedAfterTheQuietTime()
			if owed != 0 {
				t.Errorf("%d apps still recorded to start again, want none", owed)
			}
		})
	}
}

// The hanging stop holds the app, so the release's own resume of it waits or is refused.
func TestSuspendRelease_AClusterThatHangsTheStopOfAnAppEndsWithItRunning(t *testing.T) {
	f := newReleaseFixture(t)
	released := make(chan struct{})
	f.cluster.hangPause = sync.OnceFunc(func() {
		go func() { defer close(released); f.release() }()
		f.waitFor("the release to lift the suspension", func() bool {
			var suspended int
			err := f.store.DB().QueryRow(`SELECT count(*) FROM abuse_suspensions`).Scan(&suspended)
			return err == nil && suspended == 0
		})
		time.Sleep(time.Second)
	})

	f.suspend()
	<-released

	f.wantAllOpen()
}

// A stop that fails after it scaled the app down leaves it PAUSING, which a resume alone refuses.
func TestSuspendRelease_AStopThatFailsHalfWayAfterwardsIsOpenedAgain(t *testing.T) {
	f := newReleaseFixture(t)
	f.hooks.hang["web"] = func() {
		f.release()
		f.cluster.AppPodsGoneErr = errors.New("the pods did not go in time")
	}
	f.hooks.after["web"] = func() { f.cluster.AppPodsGoneErr = nil }

	f.suspend()

	f.wantAllOpen()
}

func TestSuspendRelease_WhatCannotBeOpenedAgainIsNamedAndKeptForTheNextRelease(t *testing.T) {
	f := newReleaseFixture(t)
	f.hooks.hang["web"] = func() {
		f.release()
		f.cluster.AppResumeErr = errors.New("the API server is down")
	}

	result := f.suspend()

	if len(result.AppsFailed) == 0 || !strings.Contains(result.AppsFailed[0].Reason, "could not be started again") || strings.Contains(result.AppsFailed[0].Reason, "suspend the account") {
		t.Errorf("apps failed = %+v, want web named, with no click asked for", result.AppsFailed)
	}
	owed := f.owedAfterTheQuietTime()
	if owed != 1 {
		t.Fatalf("%d apps recorded to start again, want web", owed)
	}
	f.cluster.AppResumeErr = nil
	f.release()
	f.wantAllOpen()
}

func TestSuspendRelease_SuspendedAgainWhileTheFirstRunsEndsWithEverythingStopped(t *testing.T) {
	for _, hanging := range stopOrder {
		t.Run(hanging, func(t *testing.T) {
			f := newReleaseFixture(t)
			f.hooks.hang[hanging] = func() { f.release(); f.suspend() }

			f.suspend()

			f.wantAllClosed()
			if f.recordedToRestart() != 2 {
				t.Errorf("%d apps recorded to start again, want each of the 2 once", f.recordedToRestart())
			}
			f.release()
			f.wantAllOpen()
		})
	}
}

func TestSuspendRelease_SuspendedAgainWhileAHungStopIsOpenedAgainStaysClosed(t *testing.T) {
	f := newReleaseFixture(t)
	f.hooks.hang["sites"] = func() {
		f.release()
		f.sites.onRoute = func() { f.suspend() }
	}

	f.suspend()

	f.wantAllClosed()
	if f.recordedToRestart() != 2 {
		t.Errorf("%d apps recorded to start again, want each of the 2 once", f.recordedToRestart())
	}
	f.release()
	f.wantAllOpen()
}
