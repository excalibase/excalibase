package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Defaults of the watcher image reconcile.
const (
	// DefaultWatcherRollPause is the wait between two projects' rolls, so a new
	// image reaches the fleet one project at a time and a bad one stops early.
	DefaultWatcherRollPause = 30 * time.Second
	// DefaultWatcherRollRetry is how soon a project whose roll failed, or did not
	// take, is tried again: every try mints the project's bus credential and
	// restarts its realtime.
	DefaultWatcherRollRetry = 30 * time.Minute
)

// WatcherImageReconcilerConfig wires the reconciler.
type WatcherImageReconcilerConfig struct {
	Instances storage.InstanceStore
	// Kube reads a Kubernetes project's watcher pods; nil leaves those projects alone.
	Kube k8s.KubeClient
	// Docker reads a single host's watcher containers; nil leaves those projects alone.
	Docker HostContainerInspector
	// Want is the image each kind of watcher should run.
	Want provisioner.WatcherImageWant
	// HoldProject takes the project's lifecycle lease and reads it under the
	// lease, admitting only an ACTIVE project; ErrProjectOperationRunning when
	// another operation holds it.
	HoldProject func(ctx context.Context, projectID string) (*domain.DatabaseInstance, func(), error)
	// RestartReplication redeploys the project's watchers on the configured images.
	RestartReplication func(ctx context.Context, inst *domain.DatabaseInstance) error
	Pause              time.Duration
	RetryAfter         time.Duration
	// Wait sleeps for d, or returns the context's error when it ends first.
	Wait func(ctx context.Context, d time.Duration) error
	Now  func() time.Time
}

// HostContainerInspector reads a single host's container by name.
type HostContainerInspector interface {
	ContainerState(ctx context.Context, name string) (provisioner.ContainerState, error)
}

// WatcherImageReconciler rolls the realtime watchers of running projects onto
// the configured WATCHER_IMAGE and DOCUMENTDB_WATCHER_IMAGE (EXC-1156). A
// project's watcher is installed when the project is created, restored or
// resumed, so a changed image (a security patch) never reached a database that
// kept running. Only the watcher is redeployed: the customer's database is not
// restarted. Its realtime streams reconnect, which takes seconds.
type WatcherImageReconciler struct {
	cfg WatcherImageReconcilerConfig
	// tried is when each project's roll was last attempted.
	tried map[string]time.Time
}

// WatcherImageReport is what one pass did.
type WatcherImageReport struct {
	// Rolled counts projects whose watchers now run the configured images.
	Rolled int
	Failed []error
}

// NewWatcherImageReconciler builds a reconciler.
func NewWatcherImageReconciler(cfg WatcherImageReconcilerConfig) *WatcherImageReconciler {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Wait == nil {
		cfg.Wait = sleepOrStop
	}
	if cfg.Pause == 0 {
		cfg.Pause = DefaultWatcherRollPause
	}
	if cfg.RetryAfter == 0 {
		cfg.RetryAfter = DefaultWatcherRollRetry
	}
	return &WatcherImageReconciler{cfg: cfg, tried: map[string]time.Time{}}
}

func sleepOrStop(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Reconcile rolls every running project whose watcher runs another image than
// configured, one project at a time with a pause between.
func (r *WatcherImageReconciler) Reconcile(ctx context.Context) WatcherImageReport {
	var report WatcherImageReport
	instances, err := r.cfg.Instances.FindAll()
	if err != nil {
		report.Failed = append(report.Failed, fmt.Errorf(listProjectsFailed, err))
		return report
	}
	attempted := false
	for _, inst := range instances {
		stale, err := r.isStale(ctx, inst)
		if err != nil {
			report.Failed = append(report.Failed, fmt.Errorf(errProjectFmt, inst.ProjectID, err))
			continue
		}
		if !stale {
			continue
		}
		if attempted && r.cfg.Wait(ctx, r.cfg.Pause) != nil {
			return report
		}
		attempted = true
		rolled, err := r.roll(ctx, inst.ProjectID)
		if err != nil {
			report.Failed = append(report.Failed, fmt.Errorf(errProjectFmt, inst.ProjectID, err))
		}
		if rolled {
			report.Rolled++
		}
	}
	return report
}

// isStale is a project worth a roll: one that runs watchers, is not waiting out
// a failed try, and has one on another image than configured.
func (r *WatcherImageReconciler) isStale(ctx context.Context, inst *domain.DatabaseInstance) (bool, error) {
	if !r.runsWatchers(inst) || r.coolingDown(inst.ProjectID) {
		return false, nil
	}
	live, err := r.live(ctx, inst)
	if err != nil {
		return false, err
	}
	return len(live.Stale(r.cfg.Want)) > 0, nil
}

// runsWatchers is a running, registered Postgres project this reconciler can read.
func (r *WatcherImageReconciler) runsWatchers(inst *domain.DatabaseInstance) bool {
	if inst == nil || inst.DBType != domain.PostgreSQL || inst.NoDatabase || inst.IsReadReplica() ||
		inst.Status != string(domain.StatusActive) {
		return false
	}
	if inst.DeploymentMode == domain.ModeDocker {
		return r.cfg.Docker != nil
	}
	return r.cfg.Kube != nil
}

func joinKinds(kinds []string) string { return strings.Join(kinds, " and ") }

func (r *WatcherImageReconciler) coolingDown(projectID string) bool {
	at, ok := r.tried[projectID]
	return ok && r.cfg.Now().Sub(at) < r.cfg.RetryAfter
}

// live reads the images the project's watchers run now.
func (r *WatcherImageReconciler) live(ctx context.Context, inst *domain.DatabaseInstance) (provisioner.WatcherImages, error) {
	if inst.DeploymentMode == domain.ModeDocker {
		return r.liveContainers(ctx, inst)
	}
	pods, err := r.cfg.Kube.GetPods(ctx, inst.Namespace, provisioner.WatcherComponentLabel+"="+provisioner.WatcherComponentValue)
	if err != nil {
		return provisioner.WatcherImages{}, fmt.Errorf("list the watcher pods: %w", err)
	}
	return provisioner.LiveWatcherImages(pods), nil
}

func (r *WatcherImageReconciler) liveContainers(ctx context.Context, inst *domain.DatabaseInstance) (provisioner.WatcherImages, error) {
	var live provisioner.WatcherImages
	row, err := r.runningImage(ctx, provisioner.WatcherContainerName(inst.ProjectID))
	if err != nil {
		return live, err
	}
	if row != "" {
		live.Row = []string{row}
	}
	if !inst.DocumentDB {
		return live, nil
	}
	document, err := r.runningImage(ctx, provisioner.DocumentWatcherContainerName(inst.ProjectID))
	if err != nil {
		return live, err
	}
	if document != "" {
		live.Document = []string{document}
	}
	return live, nil
}

// runningImage is the image of a container that is up; "" for one that is not.
func (r *WatcherImageReconciler) runningImage(ctx context.Context, name string) (string, error) {
	state, err := r.cfg.Docker.ContainerState(ctx, name)
	if err != nil {
		return "", fmt.Errorf("inspect the watcher container: %w", err)
	}
	if !state.Found || !state.Running {
		return "", nil
	}
	return state.Image, nil
}

// roll redeploys the project's watchers while holding its lease, on the
// project and the pods as they are under the lease: the pass's snapshot can be
// minutes old, and a pause or a resume since then must win. A project another
// operation holds, or that is no longer active, is left for the next pass.
func (r *WatcherImageReconciler) roll(pass context.Context, projectID string) (bool, error) {
	held, release, err := r.cfg.HoldProject(pass, projectID)
	if errors.Is(err, ErrProjectOperationRunning) || errors.Is(err, ErrProjectNotActive) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("hold the project to roll its watcher: %w", err)
	}
	defer release()
	if !r.runsWatchers(held) {
		return false, nil
	}
	before, err := r.live(pass, held)
	if err != nil {
		return false, err
	}
	kinds := before.Stale(r.cfg.Want)
	if len(kinds) == 0 {
		return false, nil
	}
	r.tried[projectID] = r.cfg.Now()
	// Helm waits for the pods to be ready, as an install does: a shorter
	// deadline cancels an upgrade half way and leaves the release pending.
	ctx, cancel := context.WithTimeout(pass, k8s.HelmApplyBudget)
	defer cancel()
	if err := r.cfg.RestartReplication(ctx, held); err != nil {
		metrics.WatcherImageRolled(metrics.WatcherRollFailed)
		return false, fmt.Errorf("roll the %s watcher onto the configured image: %w", joinKinds(kinds), err)
	}
	after, err := r.live(pass, held)
	if err != nil {
		return false, err
	}
	if still := after.Stale(r.cfg.Want); len(still) > 0 {
		metrics.WatcherImageRolled(metrics.WatcherRollStillStale)
		return false, fmt.Errorf("the %s watcher still runs another image than configured after its redeploy", joinKinds(still))
	}
	metrics.WatcherImageRolled(metrics.WatcherRollDone)
	log.Printf("watcher image reconcile: project %s: rolled the %s watcher onto the configured image", projectID, joinKinds(kinds))
	return true, nil
}

// Start reconciles on a timer while this replica leads; the first pass runs at once.
func (r *WatcherImageReconciler) Start(ctx context.Context, leader LeaderChecker, every time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		r.reconcileIfLeader(ctx, leader)
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				r.reconcileIfLeader(ctx, leader)
			}
		}
	}()
	return cancel
}

func (r *WatcherImageReconciler) reconcileIfLeader(ctx context.Context, leader LeaderChecker) {
	ok, err := leader.IsLeader(ctx)
	if err != nil {
		log.Printf("ERROR: watcher image reconcile: leadership check: %v", err)
		return
	}
	if !ok {
		return
	}
	for _, failure := range r.Reconcile(ctx).Failed {
		log.Printf("ERROR: watcher image reconcile: %v (realtime keeps running on the older image)", failure)
	}
}
