package k8s

import (
	"context"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes/fake"
	clientgotesting "k8s.io/client-go/testing"

	"github.com/excalibase/provisioning-poc/internal/config"
)

func deadlineOf(t *testing.T, obj *unstructured.Unstructured) int64 {
	t.Helper()
	seconds, _, err := unstructured.NestedInt64(obj.Object, "spec", "activeDeadlineSeconds")
	if err != nil {
		t.Fatal(err)
	}
	return seconds
}

func testDeadlinePolicy(t *testing.T) *unstructured.Unstructured {
	t.Helper()
	policy, err := BuildMySQLBackupPolicy(MySQLBackupOpts{
		ProjectID: "proj1", Namespace: "ns", Schedule: "0 0 * * *",
		Plan: config.TierConfig{Instances: 1, CPU: "0.5", Memory: "1Gi"}, Disk: "5Gi",
		Store: MySQLBackupStore{Bucket: "backups", Endpoint: "https://s3.example"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

func TestBuildMySQLBackupPolicy_HasADeadline(t *testing.T) {
	if got := deadlineOf(t, testDeadlinePolicy(t)); got != 12*60*60 {
		t.Errorf("deadline %d, want 12 h", got)
	}
}

func TestWithMySQLBackupSchedule_GivesAnOlderPolicyItsDeadline(t *testing.T) {
	old := testDeadlinePolicy(t)
	unstructured.RemoveNestedField(old.Object, "spec", "activeDeadlineSeconds")
	next, err := WithMySQLBackupSchedule(old, "0 1 * * *", config.TierConfig{Instances: 1, CPU: "0.5", Memory: "1Gi"})
	if err != nil {
		t.Fatal(err)
	}
	if got := deadlineOf(t, next); got != 12*60*60 {
		t.Errorf("deadline %d, want 12 h", got)
	}
}

func TestBuildManualMySQLBackupJob_AlwaysHasADeadline(t *testing.T) {
	cron := MockMOCOBackupCronJob("ns", "proj1-mysql", "moco-backup:1", "https://s3.example")
	job, err := BuildManualMySQLBackupJob(cron, time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	if got := deadlineOf(t, job); got != 12*60*60 {
		t.Errorf("a job from a CronJob without one: deadline %d, want 12 h", got)
	}
	_ = unstructured.SetNestedField(cron.Object, int64(600), "spec", "jobTemplate", "spec", "activeDeadlineSeconds")
	job, err = BuildManualMySQLBackupJob(cron, time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	if got := deadlineOf(t, job); got != 600 {
		t.Errorf("deadline %d, want the CronJob's 600", got)
	}
}

// A Job deleted without a propagation policy leaves its pod, and the pod its work volume claim.
func TestDeleteJobWithPods(t *testing.T) {
	clientset := fake.NewSimpleClientset(&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "j1", Namespace: "ns"}})
	client := &Client{clientset: clientset}
	if err := client.DeleteJobWithPods(context.Background(), "ns", "j1"); err != nil {
		t.Fatal(err)
	}
	var policy metav1.DeletionPropagation
	for _, action := range clientset.Actions() {
		if deletion, ok := action.(clientgotesting.DeleteActionImpl); ok {
			if p := deletion.DeleteOptions.PropagationPolicy; p != nil {
				policy = *p
			}
		}
	}
	if policy != metav1.DeletePropagationBackground {
		t.Errorf("propagation %q, want Background", policy)
	}
	if err := client.DeleteJobWithPods(context.Background(), "ns", "j1"); err != nil {
		t.Errorf("a job already gone: %v", err)
	}
}
