package dockerapps_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/dockerapps"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// memory is one app and its deploys, as the platform's database keeps them.
type memory struct {
	mu      sync.Mutex
	app     apphost.App
	deploys []*apphost.Deploy // newest last
}

type memoryApps struct {
	apphost.Store
	*memory
}

func (m memoryApps) Get(string, string) (*apphost.App, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	app := m.app
	return &app, nil
}

func (m memoryApps) List(string) ([]*apphost.App, error) {
	app, err := m.Get("", "")
	return []*apphost.App{app}, err
}

func (m memoryApps) Transition(_, _ string, from []string, to string) (*apphost.App, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !slices.Contains(from, m.app.Status) {
		return nil, apphost.ErrAppStatusConflict
	}
	m.app.Status = to
	app := m.app
	return &app, nil
}

func (m memoryApps) Stop(projectID, id string, from []string, _ apphost.StoppedBy) (*apphost.App, error) {
	return m.Transition(projectID, id, from, apphost.StatusPausing)
}

func (m memoryApps) Resumed(projectID, id, _ string) (*apphost.App, error) {
	return m.Transition(projectID, id, []string{apphost.StatusResuming}, apphost.StatusRunning)
}

func (memoryApps) RecordLifecycleFailure(string, string, *apphost.LifecycleFailure) error { return nil }

type memoryDeploys struct {
	apphost.DeployStore
	*memory
}

func (m memoryDeploys) edit(id string, change func(*apphost.Deploy)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, deploy := range m.deploys {
		if deploy.ID == id {
			change(deploy)
		}
	}
	return nil
}

func (m memoryDeploys) Create(deploy *apphost.Deploy) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	deploy.Revision = len(m.deploys) + 1
	stored := *deploy
	m.deploys = append(m.deploys, &stored)
	return nil
}

func (m memoryDeploys) UpdateStatus(id, status, reason string, finishedAt *time.Time) error {
	return m.edit(id, func(d *apphost.Deploy) { d.Status, d.FailureReason, d.FinishedAt = status, reason, finishedAt })
}

func (m memoryDeploys) UpdateReport(id string, report *apphost.DeployReport) error {
	return m.edit(id, func(d *apphost.Deploy) { d.Spec.Report = report })
}

func (memoryDeploys) ClaimWatch(string, string, time.Duration) (bool, error) { return true, nil }
func (memoryDeploys) ReleaseWatch(string, string) error                      { return nil }

func (m memoryDeploys) Finish(id, status, reason string, finishedAt time.Time, appStatus string) error {
	return m.edit(id, func(d *apphost.Deploy) {
		d.Status, d.FailureReason, d.FinishedAt = status, reason, &finishedAt
		if appStatus != "" {
			m.app.Status = appStatus
		}
	})
}

func (m memoryDeploys) ListByApp(_, _ string, limit int) ([]*apphost.Deploy, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var newestFirst []*apphost.Deploy
	for _, deploy := range slices.Backward(m.deploys) {
		read := *deploy
		newestFirst = append(newestFirst, &read)
	}
	if limit > 0 && len(newestFirst) > limit {
		newestFirst = newestFirst[:limit]
	}
	return newestFirst, nil
}

func (m memoryDeploys) first(match func(*apphost.Deploy) bool) (*apphost.Deploy, error) {
	deploys, err := m.ListByApp("", "", 0)
	if at := slices.IndexFunc(deploys, match); at >= 0 {
		return deploys[at], err
	}
	return nil, err
}

func (m memoryDeploys) ListUnfinished() ([]*apphost.Deploy, error) {
	deploys, err := m.ListByApp("", "", 0)
	return slices.DeleteFunc(deploys, func(d *apphost.Deploy) bool { return d.FinishedAt != nil }), err
}

func (m memoryDeploys) GetLatest(string, string) (*apphost.Deploy, error) {
	return m.first(func(*apphost.Deploy) bool { return true })
}

func (m memoryDeploys) GetLastSucceeded(string, string) (*apphost.Deploy, error) {
	return m.first(func(d *apphost.Deploy) bool { return d.Status == apphost.DeployStatusSucceeded })
}

func (m memoryDeploys) Get(_, _, id string) (*apphost.Deploy, error) {
	return m.first(func(d *apphost.Deploy) bool { return d.ID == id })
}

type onlyDigest struct{}

func (onlyDigest) Resolve(context.Context, string, *apphost.RegistryCredential) (string, error) {
	return "sha256:" + strings.Repeat("ab", 32), nil
}

type freePlan struct{}

func (freePlan) ProjectPlanTier(context.Context, string) (domain.TierType, error) {
	return domain.Free, nil
}

func (freePlan) TierConfig(context.Context, domain.TierType) (config.TierConfig, error) {
	return config.TierConfig{Instances: 1, MaxApps: 2}, nil
}

// deployOnPort deploys the app's image on a port and waits for the end given.
func deployOnPort(t *testing.T, svc *service.AppDeployService, deploys memoryDeploys, image string, port int, want string) {
	t.Helper()
	deploys.mu.Lock()
	deploys.app.Image, deploys.app.Port = image, port
	projectID, appID := deploys.app.ProjectID, deploys.app.ID
	deploys.mu.Unlock()
	started, err := svc.DeployApp(context.Background(), projectID, appID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		got, _ := deploys.Get("", "", started.ID)
		if got.Status == want {
			return
		}
		if got.FinishedAt != nil || time.Now().After(deadline) {
			t.Fatalf("the deploy on port %d is %s (%s), want %s", port, got.Status, got.FailureReason, want)
		}
	}
}

// requireRoutedToTheRunningPort is an edge that sends visitors to 8080, where the copies listen, and not to 9191.
func requireRoutedToTheRunningPort(t *testing.T, when, edge string) {
	t.Helper()
	if !strings.Contains(edge, ":8080") || strings.Contains(edge, ":9191") {
		t.Fatalf("%s the edge sends visitors to a port the app does not listen on:\n%s", when, edge)
	}
}

// On a single server a deploy to another port fails, the version before keeps serving, and a pause and resume brings
// that version back on the port it listens on.
func TestResumeAfterAFailedDeployToAnotherPortRoutesToThePortThatRuns(t *testing.T) {
	ctx := context.Background()
	host, app, namespace, route := dockerapps.NewTestHost(t)
	stored := &memory{app: *app}
	deploys := memoryDeploys{memory: stored}
	instances := fakestore.NewInstances()
	instances.Items[app.ProjectID] = &domain.DatabaseInstance{ProjectID: app.ProjectID, Namespace: namespace}
	svc := service.NewAppDeployService(memoryApps{memory: stored}, deploys, host, instances, nil, dockerapps.RenderOptions("apps.example.com", "runsc"))
	svc.SetImageResolver(onlyDigest{})
	svc.SetPlanTiers(freePlan{})
	svc.SetNamespaceQuotaTiers(freePlan{})

	deployOnPort(t, svc, deploys, "busybox:1.37", 8080, apphost.DeployStatusSucceeded)
	deployOnPort(t, svc, deploys, "busybox-broken:1", 9191, apphost.DeployStatusFailed)
	requireRoutedToTheRunningPort(t, "after the failed deploy", route())

	if _, err := svc.PauseApp(ctx, app.ProjectID, app.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ResumeApp(ctx, app.ProjectID, app.ID, "dev-1"); err != nil {
		t.Fatal(err)
	}
	requireRoutedToTheRunningPort(t, "after pause and resume", route())
}
