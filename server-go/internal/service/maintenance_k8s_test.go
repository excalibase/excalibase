package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	maintenanceOldImage = "registry.example/pg:17@sha256:aaaa"
	maintenanceKey      = "org-p1/p1-postgres"
)

type maintenanceK8sWorld struct {
	mock    *k8s.MockClient
	patcher *K8sMaintenancePatcher
	inst    *domain.DatabaseInstance
	target  string
	now     time.Time
	// react runs on every wait: the test plays the operator.
	react func(w *maintenanceK8sWorld)
}

func newMaintenanceK8sWorld(t *testing.T) *maintenanceK8sWorld {
	t.Helper()
	config.PublishPostgresCatalogForTest()
	target, err := config.PostgresImage("17")
	if err != nil {
		t.Fatal(err)
	}
	mock := k8s.NewMockClient()
	cluster := k8s.BuildPostgreSQLCluster(k8s.PostgreSQLClusterOpts{
		ProjectID: "p1", Infra: domain.NewInfraNames("p1"), Namespace: "org-p1", ImageName: maintenanceOldImage,
		Backup: &k8s.BackupOpts{Schedule: "0 0 * * *", RetentionDays: 7, Bucket: "bkt", SecretName: k8s.BackupCredentialsSecretName},
	})
	mock.CRDs[maintenanceKey] = cluster
	w := &maintenanceK8sWorld{
		mock: mock, target: target, now: time.Date(2026, 11, 29, 2, 30, 0, 0, time.UTC),
		inst: &domain.DatabaseInstance{ProjectID: "p1", Infra: domain.NewInfraNames("p1"), Namespace: "org-p1", PostgresVersion: "17", Status: "ACTIVE"},
	}
	w.serveOn(maintenanceOldImage, 2)
	w.completedBackup("b1")
	w.patcher = NewK8sMaintenancePatcher(K8sMaintenancePatcherConfig{
		Client: mock,
		Now:    func() time.Time { return w.now },
		Sleep: func(ctx context.Context, d time.Duration) error {
			w.now = w.now.Add(d)
			if w.react != nil {
				w.react(w)
			}
			return ctx.Err()
		},
	})
	return w
}

func (w *maintenanceK8sWorld) cluster() *unstructured.Unstructured {
	return w.mock.CRDs[maintenanceKey]
}

func (w *maintenanceK8sWorld) image() string {
	image, _, _ := unstructured.NestedString(w.cluster().Object, "spec", "imageName")
	return image
}

// serveOn makes the cluster healthy with `instances` pods all on image.
func (w *maintenanceK8sWorld) serveOn(image string, instances int64) {
	status := map[string]interface{}{
		"phase": "Cluster in healthy state", "currentPrimary": "p1-postgres-1",
		"instances": instances, "readyInstances": instances,
		"pgDataImageInfo": map[string]interface{}{"majorVersion": int64(17)},
	}
	_ = unstructured.SetNestedMap(w.cluster().Object, status, "status")
	pods := []corev1.Pod{}
	for i := int64(0); i < instances; i++ {
		pods = append(pods, corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "p1-postgres-" + string(rune('1'+i)), Labels: map[string]string{"cnpg.io/cluster": "p1-postgres", "cnpg.io/podRole": "instance"}},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "postgres", Image: image}}},
			Status:     corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
		})
	}
	w.mock.Pods["org-p1"] = pods
}

func (w *maintenanceK8sWorld) completedBackup(name string) {
	backup := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "postgresql.cnpg.io/v1", "kind": "Backup",
		"metadata": map[string]interface{}{"name": name, "namespace": "org-p1"},
		"spec":     map[string]interface{}{"cluster": map[string]interface{}{"name": "p1-postgres"}},
		"status":   map[string]interface{}{"phase": "completed"},
	}}
	w.mock.CRDs["org-p1/"+name] = backup
}

func (w *maintenanceK8sWorld) setBackupPhase(name, phase string) {
	_ = unstructured.SetNestedField(w.mock.CRDs["org-p1/"+name].Object, phase, "status", "phase")
}

// operator follows the image: once the spec names an image the pods run it.
func (w *maintenanceK8sWorld) operatorFollowsImage() {
	w.react = func(w *maintenanceK8sWorld) { w.serveOn(w.image(), 2) }
}

func TestMaintenanceK8s_PrepareReadsTheLiveClusterAndNamesTheCatalogueImage(t *testing.T) {
	w := newMaintenanceK8sWorld(t)
	plan, err := w.patcher.Prepare(context.Background(), w.inst)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Major != "17" || plan.FromImage != maintenanceOldImage || plan.ToImage != w.target {
		t.Fatalf("plan = %+v", plan)
	}
}

func TestMaintenanceK8s_NothingToDoWhenAlreadyOnTheCatalogueImage(t *testing.T) {
	w := newMaintenanceK8sWorld(t)
	_ = unstructured.SetNestedField(w.cluster().Object, w.target, "spec", "imageName")
	if _, err := w.patcher.Prepare(context.Background(), w.inst); !errors.Is(err, ErrMaintenanceNothingToDo) {
		t.Fatalf("err = %v, want nothing to do", err)
	}
}

func TestMaintenanceK8s_NeverCrossesAMajor(t *testing.T) {
	w := newMaintenanceK8sWorld(t)
	_ = unstructured.SetNestedField(w.cluster().Object, int64(16), "status", "pgDataImageInfo", "majorVersion")
	if _, err := w.patcher.Prepare(context.Background(), w.inst); err == nil || errors.Is(err, ErrMaintenanceNothingToDo) {
		t.Fatalf("a cluster whose data is on 16 was planned for 17: %v", err)
	}
	w2 := newMaintenanceK8sWorld(t)
	w2.inst.PostgresVersion = "99"
	if _, err := w2.patcher.Prepare(context.Background(), w2.inst); err == nil {
		t.Fatal("a major outside the catalogue was planned")
	}
}

func TestMaintenanceK8s_BackupHealthDecidesPrepare(t *testing.T) {
	// Each refusal must be the backup one, not another check that happens to trip.
	cases := map[string]func(w *maintenanceK8sWorld){
		"no archive configured": func(w *maintenanceK8sWorld) {
			_ = unstructured.SetNestedSlice(w.cluster().Object, []interface{}{}, "spec", "plugins")
		},
		"archiving failing": func(w *maintenanceK8sWorld) {
			_ = unstructured.SetNestedSlice(w.cluster().Object, []interface{}{map[string]interface{}{
				"type": "ContinuousArchiving", "status": "False", "lastTransitionTime": "2026-11-29T01:00:00Z"}}, "status", "conditions")
		},
		"no completed backup": func(w *maintenanceK8sWorld) { delete(w.mock.CRDs, "org-p1/b1") },
		"a backup is running": func(w *maintenanceK8sWorld) {
			w.completedBackup("b2") // an earlier one completed: only the running one refuses
			w.setBackupPhase("b1", "started")
		},
		"cluster not healthy": func(w *maintenanceK8sWorld) {
			_ = unstructured.SetNestedField(w.cluster().Object, "Failing over", "status", "phase")
		},
	}
	for name, mutate := range cases {
		w := newMaintenanceK8sWorld(t)
		mutate(w)
		_, err := w.patcher.Prepare(context.Background(), w.inst)
		if err == nil || errors.Is(err, ErrMaintenanceNothingToDo) {
			t.Errorf("%s: err = %v, want a refusal", name, err)
		}
		if name != "cluster not healthy" && !errors.Is(err, ErrMaintenanceBackupUnhealthy) {
			t.Errorf("%s: err = %v, want a backup refusal", name, err)
		}
	}
}

func TestMaintenanceK8s_RollWaitsForEveryPodOnTheNewImage(t *testing.T) {
	w := newMaintenanceK8sWorld(t)
	plan, _ := w.patcher.Prepare(context.Background(), w.inst)
	steps := 0
	w.react = func(w *maintenanceK8sWorld) {
		steps++
		// the operator rolls the replica first, the primary a few polls later
		pods := w.mock.Pods["org-p1"]
		if steps >= 1 {
			pods[1].Spec.Containers[0].Image = w.image()
		}
		if steps >= 3 {
			pods[0].Spec.Containers[0].Image = w.image()
		}
	}
	if err := w.patcher.Roll(context.Background(), w.inst, plan); err != nil {
		t.Fatalf("roll: %v", err)
	}
	if steps < 3 {
		t.Fatalf("roll returned after %d polls, before the primary was on the new image", steps)
	}
	if w.image() != w.target {
		t.Fatalf("image = %s", w.image())
	}
}

func TestMaintenanceK8s_RollGivesUpWhenThePodsNeverServe(t *testing.T) {
	w := newMaintenanceK8sWorld(t)
	plan, _ := w.patcher.Prepare(context.Background(), w.inst)
	err := w.patcher.Roll(context.Background(), w.inst, plan) // the operator never reacts
	if !errors.Is(err, ErrMaintenanceUnhealthy) {
		t.Fatalf("err = %v, want unhealthy", err)
	}
}

func TestMaintenanceK8s_RevertPutsTheOldImageBack(t *testing.T) {
	w := newMaintenanceK8sWorld(t)
	plan, _ := w.patcher.Prepare(context.Background(), w.inst)
	_ = unstructured.SetNestedField(w.cluster().Object, w.target, "spec", "imageName")
	w.operatorFollowsImage()
	if err := w.patcher.Revert(context.Background(), w.inst, plan); err != nil {
		t.Fatal(err)
	}
	if w.image() != maintenanceOldImage {
		t.Fatalf("image = %s, want the old one", w.image())
	}
}

func TestMaintenanceK8s_RevertReportsAnOldImageThatDoesNotServe(t *testing.T) {
	w := newMaintenanceK8sWorld(t)
	plan, _ := w.patcher.Prepare(context.Background(), w.inst)
	_ = unstructured.SetNestedField(w.cluster().Object, w.target, "spec", "imageName")
	w.serveOn(w.target, 2) // never follows back
	if err := w.patcher.Revert(context.Background(), w.inst, plan); err == nil {
		t.Fatal("a revert that never served reported success")
	}
}

func TestMaintenanceK8s_UpdateRetriesAConflict(t *testing.T) {
	w := newMaintenanceK8sWorld(t)
	plan, _ := w.patcher.Prepare(context.Background(), w.inst)
	w.mock.UpdateCRDConflicts = 2
	w.operatorFollowsImage()
	if err := w.patcher.Roll(context.Background(), w.inst, plan); err != nil {
		t.Fatalf("roll after conflicts: %v", err)
	}
}

func TestMaintenanceK8s_ServingMeansTheNewImageOnEveryPod(t *testing.T) {
	w := newMaintenanceK8sWorld(t)
	plan, _ := w.patcher.Prepare(context.Background(), w.inst)
	if ok, _ := w.patcher.Serving(context.Background(), w.inst, plan); ok {
		t.Fatal("serving on the old image reported as new")
	}
	_ = unstructured.SetNestedField(w.cluster().Object, w.target, "spec", "imageName")
	w.serveOn(w.target, 2)
	if ok, err := w.patcher.Serving(context.Background(), w.inst, plan); err != nil || !ok {
		t.Fatalf("serving = %v, %v", ok, err)
	}
}

func TestMaintenanceK8s_APlanNeedsACurrentImageOfTheProjectsMajor(t *testing.T) {
	for name, image := range map[string]string{
		"empty":         "",
		"another major": "registry.example/pg:16@sha256:aaaa",
		"no tag":        "registry.example/pg@sha256:aaaa",
	} {
		w := newMaintenanceK8sWorld(t)
		_ = unstructured.SetNestedField(w.cluster().Object, image, "spec", "imageName")
		if _, err := w.patcher.Prepare(context.Background(), w.inst); err == nil || errors.Is(err, ErrMaintenanceNothingToDo) {
			t.Errorf("%s: err = %v, want a refusal", name, err)
		}
	}
}

func TestMaintenanceK8s_AClusterThatDoesNotReportItsDataMajorIsNotChanged(t *testing.T) {
	w := newMaintenanceK8sWorld(t)
	unstructured.RemoveNestedField(w.cluster().Object, "status", "pgDataImageInfo")
	if _, err := w.patcher.Prepare(context.Background(), w.inst); err == nil || errors.Is(err, ErrMaintenanceNothingToDo) {
		t.Fatalf("err = %v, want a refusal", err)
	}
}

func TestMaintenanceK8s_RevertIsSafeOnlyWhileTheClusterNamesTheUpdateAndItsMajor(t *testing.T) {
	w := newMaintenanceK8sWorld(t)
	plan, _ := w.patcher.Prepare(context.Background(), w.inst)
	if safe, _ := w.patcher.RevertSafe(context.Background(), w.inst, plan); safe {
		t.Fatal("safe while the cluster still names the old image")
	}
	_ = unstructured.SetNestedField(w.cluster().Object, w.target, "spec", "imageName")
	if safe, err := w.patcher.RevertSafe(context.Background(), w.inst, plan); err != nil || !safe {
		t.Fatalf("safe = %v, %v while the cluster names the update", safe, err)
	}
	_ = unstructured.SetNestedField(w.cluster().Object, int64(18), "status", "pgDataImageInfo", "majorVersion")
	if safe, _ := w.patcher.RevertSafe(context.Background(), w.inst, plan); safe {
		t.Fatal("safe although the data major changed")
	}
}

func TestMaintenanceK8s_BudgetCoversARollAndItsRollback(t *testing.T) {
	w := newMaintenanceK8sWorld(t)
	if got, want := w.patcher.Budget(), maintenanceRollTimeout+maintenanceRevertTimeout; got != want {
		t.Fatalf("budget = %s, want %s", got, want)
	}
}

func TestMaintenanceK8s_RevertIsNotSafeWhenTheDataMajorIsUnknown(t *testing.T) {
	w := newMaintenanceK8sWorld(t)
	plan, _ := w.patcher.Prepare(context.Background(), w.inst)
	_ = unstructured.SetNestedField(w.cluster().Object, w.target, "spec", "imageName")
	unstructured.RemoveNestedField(w.cluster().Object, "status", "pgDataImageInfo")
	if safe, _ := w.patcher.RevertSafe(context.Background(), w.inst, plan); safe {
		t.Fatal("safe although the cluster reports no data major")
	}
}

func TestMaintenanceK8s_AlreadyBackNeedsTheOldImageAndAKnownMajor(t *testing.T) {
	w := newMaintenanceK8sWorld(t)
	plan, _ := w.patcher.Prepare(context.Background(), w.inst)
	if back, err := w.patcher.AlreadyBack(context.Background(), w.inst, plan); err != nil || !back {
		t.Fatalf("on the old image: %v, %v", back, err)
	}
	unstructured.RemoveNestedField(w.cluster().Object, "status", "pgDataImageInfo")
	if back, _ := w.patcher.AlreadyBack(context.Background(), w.inst, plan); back {
		t.Fatal("back although the data major is unknown")
	}
	w2 := newMaintenanceK8sWorld(t)
	plan2, _ := w2.patcher.Prepare(context.Background(), w2.inst)
	_ = unstructured.SetNestedField(w2.cluster().Object, w2.target, "spec", "imageName")
	if back, _ := w2.patcher.AlreadyBack(context.Background(), w2.inst, plan2); back {
		t.Fatal("back while the cluster names the update's image")
	}
}

// EXC-994: a database asleep in the warm pool is not unhealthy; it is left
// alone this window, and the updater tells its owner why.
func TestMaintenanceK8s_LeavesAnAsleepDatabaseAlone(t *testing.T) {
	w := newMaintenanceK8sWorld(t)
	w.cluster().SetAnnotations(map[string]string{k8s.FencedInstancesAnnotation: `["*"]`})
	_ = unstructured.SetNestedField(w.cluster().Object, int64(0), "status", "readyInstances")
	// Not the pool's fence: refused as an unhealthy cluster, exactly as before.
	if _, err := w.patcher.Prepare(context.Background(), w.inst); err == nil || errors.Is(err, ErrMaintenanceAsleep) {
		t.Fatalf("always-on fenced: err = %v", err)
	}
	w.cluster().SetLabels(map[string]string{k8s.ServerlessLabel: "true"})
	if _, err := w.patcher.Prepare(context.Background(), w.inst); !errors.Is(err, ErrMaintenanceAsleep) {
		t.Fatalf("err = %v, want asleep", err)
	}
}
