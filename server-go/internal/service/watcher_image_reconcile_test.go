package service

import (
	"context"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	imgOld    = "docker.io/excalibase/excalibase-watcher-go:main-old@sha256:aaa"
	imgNew    = "docker.io/excalibase/excalibase-watcher-go:main-new@sha256:bbb"
	docOld    = "docker.io/excalibase/excalibase-watcher-go:main-docold@sha256:ccc"
	docNew    = "docker.io/excalibase/excalibase-watcher-go:main-docnew@sha256:ddd"
	rollLabel = "app.kubernetes.io/instance"
)

type imageHarness struct {
	rec      *WatcherImageReconciler
	store    *storage.FileSystemStore
	kube     *k8s.MockClient
	restarts []string
	waits    []time.Duration
	now      time.Time
	// lease stands for the project lease; by default it admits an ACTIVE project as the store holds it now.
	lease func(ctx context.Context, projectID string) (*domain.DatabaseInstance, func(), error)
	// restart runs in place of the redeploy.
	restart func(ctx context.Context, inst *domain.DatabaseInstance) error
}

func newImageHarness(t *testing.T, insts ...*domain.DatabaseInstance) *imageHarness {
	t.Helper()
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, inst := range insts {
		if err := store.Create(inst); err != nil {
			t.Fatal(err)
		}
	}
	h := &imageHarness{store: store, kube: k8s.NewMockClient(), now: time.Now()}
	h.kube.ApplyPodSelectors = true
	h.lease = func(_ context.Context, projectID string) (*domain.DatabaseInstance, func(), error) {
		inst, err := store.FindByProjectID(projectID)
		if err == nil {
			err = requireActive(projectID, inst.Status)
		}
		return inst, func() {
			// the fake lease holds nothing to give back
		}, err
	}
	h.restart = h.converge
	h.rec = NewWatcherImageReconciler(WatcherImageReconcilerConfig{
		Instances: store, Kube: h.kube,
		Want: provisioner.WatcherImageWant{Row: imgNew, Document: docNew},
		HoldProject: func(ctx context.Context, projectID string) (*domain.DatabaseInstance, func(), error) {
			return h.lease(ctx, projectID)
		},
		RestartReplication: func(ctx context.Context, inst *domain.DatabaseInstance) error {
			h.restarts = append(h.restarts, inst.ProjectID)
			return h.restart(ctx, inst)
		},
		Pause: 20 * time.Second,
		Wait: func(_ context.Context, d time.Duration) error {
			h.waits = append(h.waits, d)
			return nil
		},
		Now: func() time.Time { return h.now },
	})
	return h
}

func imageProject(id string) *domain.DatabaseInstance {
	return &domain.DatabaseInstance{ProjectID: id, Namespace: "ns-" + id, DBType: domain.PostgreSQL, DeploymentMode: domain.ModeK8s, Status: string(domain.StatusActive)}
}

// podsOn puts a project's watcher pods in its namespace: release name and image per pod.
func (h *imageHarness) podsOn(project string, releaseImage ...string) {
	var pods []corev1.Pod
	for i := 0; i+1 < len(releaseImage); i += 2 {
		pods = append(pods, corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:   releaseImage[i] + "-pod",
				Labels: map[string]string{provisioner.WatcherComponentLabel: provisioner.WatcherComponentValue, rollLabel: releaseImage[i]},
			},
			Spec:   corev1.PodSpec{Containers: []corev1.Container{{Name: "w", Image: releaseImage[i+1]}}},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		})
	}
	h.kube.Pods["ns-"+project] = pods
}

// converge is a redeploy that works: the project's watcher pods come back on the configured images.
func (h *imageHarness) converge(_ context.Context, inst *domain.DatabaseInstance) error {
	pods := h.kube.Pods[inst.Namespace]
	for i := range pods {
		pods[i].Spec.Containers[0].Image = imgNew
		if pods[i].Labels[rollLabel] == docRelease {
			pods[i].Spec.Containers[0].Image = docNew
		}
	}
	return nil
}

const (
	rowRelease = "excalibase-watcher"
	docRelease = "excalibase-watcher-documentdb"
)

func TestAWatcherOnAnOlderImageIsRolled(t *testing.T) {
	h := newImageHarness(t, imageProject("p1"))
	h.podsOn("p1", rowRelease, imgOld)
	report := h.rec.Reconcile(context.Background())
	if len(h.restarts) != 1 || h.restarts[0] != "p1" || report.Rolled != 1 || len(report.Failed) != 0 {
		t.Fatalf("restarts %v, report %+v", h.restarts, report)
	}
}

// The control of the one above: the same project and pod, only the image is the configured one.
func TestAWatcherOnTheConfiguredImageIsLeftAlone(t *testing.T) {
	h := newImageHarness(t, imageProject("p1"))
	h.podsOn("p1", rowRelease, imgNew)
	report := h.rec.Reconcile(context.Background())
	if len(h.restarts) != 0 || report.Rolled != 0 {
		t.Fatalf("restarts %v, report %+v", h.restarts, report)
	}
}

func TestADocumentWatcherOnAnOlderImageIsRolled(t *testing.T) {
	inst := imageProject("p1")
	inst.DocumentDB = true
	h := newImageHarness(t, inst)
	h.podsOn("p1", rowRelease, imgNew, docRelease, docOld)
	report := h.rec.Reconcile(context.Background())
	if len(h.restarts) != 1 || report.Rolled != 1 {
		t.Fatalf("restarts %v, report %+v", h.restarts, report)
	}
}

// The row watcher's image is not the document watcher's: each is held to its own.
func TestEachWatcherIsComparedWithItsOwnImage(t *testing.T) {
	inst := imageProject("p1")
	inst.DocumentDB = true
	h := newImageHarness(t, inst)
	h.podsOn("p1", rowRelease, imgNew, docRelease, docNew)
	if report := h.rec.Reconcile(context.Background()); len(h.restarts) != 0 || report.Rolled != 0 {
		t.Fatalf("restarts %v, report %+v", h.restarts, report)
	}
}

func TestAnImageThatIsNotConfiguredIsNotCompared(t *testing.T) {
	inst := imageProject("p1")
	inst.DocumentDB = true
	h := newImageHarness(t, inst)
	h.rec.cfg.Want = provisioner.WatcherImageWant{Row: imgNew}
	h.podsOn("p1", rowRelease, imgNew, docRelease, docOld)
	if report := h.rec.Reconcile(context.Background()); len(h.restarts) != 0 || report.Rolled != 0 {
		t.Fatalf("restarts %v, report %+v", h.restarts, report)
	}
}

func TestProjectsThatAreNotRunningAreSkipped(t *testing.T) {
	cases := map[string]func(*domain.DatabaseInstance){
		"paused":      func(i *domain.DatabaseInstance) { i.Status = string(domain.StatusPaused) },
		"restoring":   func(i *domain.DatabaseInstance) { i.Status = string(domain.StatusRestoring) },
		"failed":      func(i *domain.DatabaseInstance) { i.Status = string(domain.StageFailed) },
		"deleting":    func(i *domain.DatabaseInstance) { i.Status = string(domain.StatusDeleting) },
		"no database": func(i *domain.DatabaseInstance) { i.NoDatabase = true },
		"mysql":       func(i *domain.DatabaseInstance) { i.DBType = domain.MySQL },
		"replica":     func(i *domain.DatabaseInstance) { i.Kind, i.SourceProjectID = domain.KindReadReplica, "src" },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			inst := imageProject("p1")
			change(inst)
			h := newImageHarness(t, inst)
			h.podsOn("p1", rowRelease, imgOld)
			// A lease that admits any status: the skip does not lean on the lease's own check.
			h.lease = func(_ context.Context, projectID string) (*domain.DatabaseInstance, func(), error) {
				held, err := h.store.FindByProjectID(projectID)
				return held, func() {
					// nothing held
				}, err
			}
			report := h.rec.Reconcile(context.Background())
			if len(h.restarts) != 0 || report.Rolled != 0 {
				t.Fatalf("restarts %v, report %+v", h.restarts, report)
			}
		})
	}
}

// A paused project's watcher is gone; a resume installs the configured image.
func TestAProjectWithNoWatcherRunningIsNotRolled(t *testing.T) {
	h := newImageHarness(t, imageProject("p1"))
	h.podsOn("p1")
	if report := h.rec.Reconcile(context.Background()); len(h.restarts) != 0 || report.Rolled != 0 {
		t.Fatalf("restarts %v, report %+v", h.restarts, report)
	}
}

// Another operation holds the project: this pass leaves it, the next finds it still stale.
func TestAProjectAnotherOperationHoldsIsLeftForTheNextPass(t *testing.T) {
	h := newImageHarness(t, imageProject("p1"))
	h.podsOn("p1", rowRelease, imgOld)
	h.lease = func(context.Context, string) (*domain.DatabaseInstance, func(), error) {
		return nil, nil, ErrProjectOperationRunning
	}
	report := h.rec.Reconcile(context.Background())
	if len(h.restarts) != 0 || len(report.Failed) != 0 || report.Rolled != 0 {
		t.Fatalf("restarts %v, report %+v", h.restarts, report)
	}
}

// A pause that won the lease between the read and the hold must win.
func TestAProjectPausedBeforeTheLeaseIsNotRolled(t *testing.T) {
	h := newImageHarness(t, imageProject("p1"))
	h.podsOn("p1", rowRelease, imgOld)
	inner := h.lease
	h.lease = func(ctx context.Context, id string) (*domain.DatabaseInstance, func(), error) {
		inst, err := h.store.FindByProjectID(id)
		if err != nil {
			return nil, nil, err
		}
		inst.Status = string(domain.StatusPaused)
		if err := h.store.Update(inst); err != nil {
			return nil, nil, err
		}
		return inner(ctx, id)
	}
	report := h.rec.Reconcile(context.Background())
	if len(h.restarts) != 0 || len(report.Failed) != 0 {
		t.Fatalf("restarts %v, report %+v", h.restarts, report)
	}
}

// A resume that ran since the pass read the pods already put the configured image.
func TestAWatcherBroughtCurrentBeforeTheLeaseIsNotRolledAgain(t *testing.T) {
	h := newImageHarness(t, imageProject("p1"))
	h.podsOn("p1", rowRelease, imgOld)
	inner := h.lease
	h.lease = func(ctx context.Context, id string) (*domain.DatabaseInstance, func(), error) {
		h.podsOn("p1", rowRelease, imgNew)
		return inner(ctx, id)
	}
	report := h.rec.Reconcile(context.Background())
	if len(h.restarts) != 0 || report.Rolled != 0 {
		t.Fatalf("restarts %v, report %+v", h.restarts, report)
	}
}

func TestAnOldPodThatIsLeavingDoesNotCountAsStale(t *testing.T) {
	h := newImageHarness(t, imageProject("p1"))
	h.podsOn("p1", rowRelease, imgNew, rowRelease, imgOld)
	now := metav1.Now()
	h.kube.Pods["ns-p1"][1].DeletionTimestamp = &now
	if report := h.rec.Reconcile(context.Background()); len(h.restarts) != 0 || report.Rolled != 0 {
		t.Fatalf("restarts %v, report %+v", h.restarts, report)
	}
}

// One project at a time, a pause after each roll, and a project that fails does not stop the rest.
func TestProjectsAreRolledOneAtATimeWithAPauseBetween(t *testing.T) {
	h := newImageHarness(t, imageProject("p1"), imageProject("p2"), imageProject("p3"))
	for _, id := range []string{"p1", "p2", "p3"} {
		h.podsOn(id, rowRelease, imgOld)
	}
	inFlight, most := 0, 0
	h.restart = func(_ context.Context, inst *domain.DatabaseInstance) error {
		inFlight++
		most = max(most, inFlight)
		defer func() { inFlight-- }()
		if inst.ProjectID == "p2" {
			return errors.New("helm unavailable")
		}
		return h.converge(context.Background(), inst)
	}
	report := h.rec.Reconcile(context.Background())
	if len(h.restarts) != 3 || most != 1 {
		t.Fatalf("restarts %v, most in flight %d", h.restarts, most)
	}
	if report.Rolled != 2 || len(report.Failed) != 1 {
		t.Fatalf("report %+v", report)
	}
	if len(h.waits) != 2 || h.waits[0] != 20*time.Second {
		t.Fatalf("pauses %v, want 2 of 20s (none after the last)", h.waits)
	}
}

func TestAnUnreadablePodListIsReportedAndNothingIsRolled(t *testing.T) {
	h := newImageHarness(t, imageProject("p1"), imageProject("p2"))
	h.podsOn("p2", rowRelease, imgOld)
	h.kube.GetPodsError = errors.New("api server down")
	report := h.rec.Reconcile(context.Background())
	if len(h.restarts) != 0 || len(report.Failed) != 2 {
		t.Fatalf("restarts %v, report %+v", h.restarts, report)
	}
}

// A roll that fails is not retried at once on every pass: it would mint the project's bus
// credential and restart its realtime over and over.
func TestAFailedRollIsRetriedOnlyAfterTheRetryDelay(t *testing.T) {
	h := newImageHarness(t, imageProject("p1"))
	h.podsOn("p1", rowRelease, imgOld)
	h.rec.cfg.RetryAfter = time.Hour
	h.restart = func(context.Context, *domain.DatabaseInstance) error { return errors.New("helm unavailable") }
	ctx := context.Background()
	h.rec.Reconcile(ctx)
	h.now = h.now.Add(10 * time.Minute)
	h.rec.Reconcile(ctx)
	if len(h.restarts) != 1 {
		t.Fatalf("retried inside the delay: %v", h.restarts)
	}
	h.now = h.now.Add(time.Hour)
	h.rec.Reconcile(ctx)
	if len(h.restarts) != 2 {
		t.Fatalf("not retried after the delay: %v", h.restarts)
	}
}

// A roll that leaves the pods on the old image (a redeploy that did not take) is not repeated every pass.
func TestARollThatLeavesTheOldImageIsNotRepeatedEveryPass(t *testing.T) {
	h := newImageHarness(t, imageProject("p1"))
	h.podsOn("p1", rowRelease, imgOld)
	h.rec.cfg.RetryAfter = time.Hour
	h.restart = func(context.Context, *domain.DatabaseInstance) error { return nil }
	ctx := context.Background()
	report := h.rec.Reconcile(ctx)
	if report.Rolled != 0 || len(report.Failed) != 1 {
		t.Fatalf("a roll the pods did not follow counted as done: %+v", report)
	}
	h.rec.Reconcile(ctx)
	if len(h.restarts) != 1 {
		t.Fatalf("restarts %v", h.restarts)
	}
}

func TestARolledWatcherIsNotRolledAgainOnTheNextPass(t *testing.T) {
	h := newImageHarness(t, imageProject("p1"))
	h.podsOn("p1", rowRelease, imgOld)
	ctx := context.Background()
	h.rec.Reconcile(ctx)
	h.rec.Reconcile(ctx)
	if len(h.restarts) != 1 {
		t.Fatalf("restarts %v", h.restarts)
	}
}

func TestOnlyTheLeaderRollsWatchers(t *testing.T) {
	for name, leader := range map[string]LeaderChecker{"follower": followerLeadership{}, "broken": brokenLeadership{}} {
		t.Run(name, func(t *testing.T) {
			h := newImageHarness(t, imageProject("p1"))
			h.podsOn("p1", rowRelease, imgOld)
			h.rec.reconcileIfLeader(context.Background(), leader)
			if len(h.restarts) != 0 {
				t.Errorf("a replica that does not lead rolled: %v", h.restarts)
			}
		})
	}
	h := newImageHarness(t, imageProject("p1"))
	h.podsOn("p1", rowRelease, imgOld)
	h.rec.reconcileIfLeader(context.Background(), leaderLeadership{})
	if len(h.restarts) != 1 {
		t.Errorf("the leader did not roll: %v", h.restarts)
	}
}

// A stop during the pause ends the pass: no roll starts after it.
func TestAStopDuringThePauseEndsThePass(t *testing.T) {
	h := newImageHarness(t, imageProject("p1"), imageProject("p2"))
	h.podsOn("p1", rowRelease, imgOld)
	h.podsOn("p2", rowRelease, imgOld)
	h.rec.cfg.Wait = func(context.Context, time.Duration) error { return context.Canceled }
	h.rec.Reconcile(context.Background())
	if len(h.restarts) != 1 {
		t.Fatalf("restarts %v", h.restarts)
	}
}

type hostContainers map[string]provisioner.ContainerState

func (c hostContainers) ContainerState(_ context.Context, name string) (provisioner.ContainerState, error) {
	return c[name], nil
}

func hostProject(id string, documentDB bool) *domain.DatabaseInstance {
	inst := imageProject(id)
	inst.DeploymentMode = domain.ModeDocker
	inst.DocumentDB = documentDB
	return inst
}

func TestASingleHostWatcherOnAnOlderImageIsRolled(t *testing.T) {
	h := newImageHarness(t, hostProject("p1", false))
	h.rec.cfg.Kube = nil
	h.rec.cfg.Docker = hostContainers{
		provisioner.WatcherContainerName("p1"): {Found: true, Running: true, Image: imgOld},
	}
	report := h.rec.Reconcile(context.Background())
	if len(h.restarts) != 1 {
		t.Fatalf("restarts %v, report %+v", h.restarts, report)
	}
}

func TestASingleHostDocumentWatcherIsComparedWithTheDocumentImage(t *testing.T) {
	h := newImageHarness(t, hostProject("p1", true))
	h.rec.cfg.Kube = nil
	h.rec.cfg.Docker = hostContainers{
		provisioner.WatcherContainerName("p1"):         {Found: true, Running: true, Image: imgNew},
		provisioner.DocumentWatcherContainerName("p1"): {Found: true, Running: true, Image: docNew},
	}
	if h.rec.Reconcile(context.Background()); len(h.restarts) != 0 {
		t.Fatalf("restarts %v", h.restarts)
	}
	h.rec.cfg.Docker = hostContainers{
		provisioner.WatcherContainerName("p1"):         {Found: true, Running: true, Image: imgNew},
		provisioner.DocumentWatcherContainerName("p1"): {Found: true, Running: true, Image: docOld},
	}
	h.rec.Reconcile(context.Background())
	if len(h.restarts) != 1 {
		t.Fatalf("restarts %v", h.restarts)
	}
}

// A stopped container is a project the pause or a failure left; a resume redeploys it.
func TestASingleHostWatcherThatIsNotRunningIsNotRolled(t *testing.T) {
	h := newImageHarness(t, hostProject("p1", false))
	h.rec.cfg.Kube = nil
	h.rec.cfg.Docker = hostContainers{
		provisioner.WatcherContainerName("p1"): {Found: true, Running: false, Image: imgOld},
	}
	if h.rec.Reconcile(context.Background()); len(h.restarts) != 0 {
		t.Fatalf("restarts %v", h.restarts)
	}
}

// A Kubernetes pass does not read a single host's project, nor the other way round.
func TestAProjectOfTheOtherPlatformIsNotRead(t *testing.T) {
	h := newImageHarness(t, hostProject("p1", false))
	h.podsOn("p1", rowRelease, imgOld)
	if h.rec.Reconcile(context.Background()); len(h.restarts) != 0 {
		t.Fatalf("restarts %v", h.restarts)
	}
}
