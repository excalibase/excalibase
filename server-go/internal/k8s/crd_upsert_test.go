package k8s

import (
	"context"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func scheduleObject(cron string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "postgresql.cnpg.io/v1", "kind": "ScheduledBackup",
		"metadata": map[string]interface{}{"name": "nightly", "namespace": "ns"},
		"spec":     map[string]interface{}{"schedule": cron},
	}}
}

func storedSchedule(m *MockClient) string {
	cron, _, _ := unstructured.NestedString(m.CRDs["ns/nightly"].Object, "spec", "schedule")
	return cron
}

func TestStrictCRDUpdatesRefuseABareReplaceOfAnyKind(t *testing.T) {
	m := NewMockClient()
	m.StrictCRDUpdates = true
	ctx := context.Background()
	if err := m.ApplyCRD(ctx, CNPGScheduledBackupGVR, "ns", scheduleObject("a")); err != nil {
		t.Fatalf("create: %v", err)
	}
	err := m.ApplyCRD(ctx, CNPGScheduledBackupGVR, "ns", scheduleObject("b"))
	if !apierrors.IsInvalid(err) {
		t.Fatalf("a replace with no resourceVersion must be refused, got %v", err)
	}
}

func TestUpsertCRD_CreatesWhenAbsent(t *testing.T) {
	m := NewMockClient()
	m.StrictCRDUpdates = true
	if err := UpsertCRD(context.Background(), m, CNPGScheduledBackupGVR, "ns", scheduleObject("a")); err != nil {
		t.Fatal(err)
	}
	if storedSchedule(m) != "a" {
		t.Fatalf("stored %q", storedSchedule(m))
	}
}

func TestUpsertCRD_ReplacesUnderTheVersionRead(t *testing.T) {
	m := NewMockClient()
	m.StrictCRDUpdates = true
	ctx := context.Background()
	for _, cron := range []string{"a", "b", "c"} {
		if err := UpsertCRD(ctx, m, CNPGScheduledBackupGVR, "ns", scheduleObject(cron)); err != nil {
			t.Fatalf("upsert %s: %v", cron, err)
		}
	}
	if storedSchedule(m) != "c" || m.CRDs["ns/nightly"].GetResourceVersion() != "3" {
		t.Fatalf("stored %q at version %s", storedSchedule(m), m.CRDs["ns/nightly"].GetResourceVersion())
	}
}

func TestUpsertCRD_ReadsAgainWhenAnotherWriterWins(t *testing.T) {
	m := NewMockClient()
	m.StrictCRDUpdates = true
	ctx := context.Background()
	if err := UpsertCRD(ctx, m, CNPGScheduledBackupGVR, "ns", scheduleObject("a")); err != nil {
		t.Fatal(err)
	}
	m.UpdateCRDConflicts = 2
	if err := UpsertCRD(ctx, m, CNPGScheduledBackupGVR, "ns", scheduleObject("b")); err != nil {
		t.Fatalf("a conflict that clears must be retried: %v", err)
	}
	if storedSchedule(m) != "b" {
		t.Fatalf("stored %q", storedSchedule(m))
	}
}

func TestUpsertCRD_GivesUpOnAConflictThatNeverClears(t *testing.T) {
	m := NewMockClient()
	ctx := context.Background()
	if err := UpsertCRD(ctx, m, CNPGScheduledBackupGVR, "ns", scheduleObject("a")); err != nil {
		t.Fatal(err)
	}
	m.UpdateCRDConflicts = 1000
	if err := UpsertCRD(ctx, m, CNPGScheduledBackupGVR, "ns", scheduleObject("b")); !apierrors.IsConflict(err) {
		t.Fatalf("got %v", err)
	}
}

func TestStrictCRDUpdatesLeaveBuiltInKindsAlone(t *testing.T) {
	m := NewMockClient()
	m.StrictCRDUpdates = true
	settings := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]interface{}{"name": "settings"},
	}}
	for attempt := 0; attempt < 2; attempt++ {
		if err := m.ApplyCRD(context.Background(), ConfigMapGVR, "ns", settings.DeepCopy()); err != nil {
			t.Fatalf("a built-in kind accepts an unconditional replace: %v", err)
		}
	}
}
