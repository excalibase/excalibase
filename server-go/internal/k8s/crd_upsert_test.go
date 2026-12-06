package k8s

import (
	"context"
	"slices"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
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

func TestUpsertCRD_KeepsWhatTheCallerDidNotRender(t *testing.T) {
	m := NewMockClient()
	m.StrictCRDUpdates = true
	ctx := context.Background()
	live := scheduleObject("a")
	live.SetFinalizers([]string{"example.io/keep"})
	live.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "v1", Kind: "Cluster", Name: "owner", UID: "u1"}})
	live.SetAnnotations(map[string]string{"foreign/note": "kept", "mine": "old"})
	live.SetLabels(map[string]string{"foreign": "label"})
	_ = unstructured.SetNestedField(live.Object, "Healthy", "status", "phase")
	m.CRDs["ns/nightly"] = live

	desired := scheduleObject("b")
	desired.SetAnnotations(map[string]string{"mine": "new"})
	if err := UpsertCRD(ctx, m, CNPGScheduledBackupGVR, "ns", desired); err != nil {
		t.Fatal(err)
	}
	got := m.CRDs["ns/nightly"]
	if storedSchedule(m) != "b" || got.GetAnnotations()["mine"] != "new" {
		t.Fatalf("what the caller renders did not land: %v", got.Object)
	}
	if !slices.Equal(got.GetFinalizers(), []string{"example.io/keep"}) || len(got.GetOwnerReferences()) != 1 ||
		got.GetAnnotations()["foreign/note"] != "kept" || got.GetLabels()["foreign"] != "label" {
		t.Fatalf("finalizer, owner or foreign metadata lost: %v", got.Object)
	}
	if phase, _, _ := unstructured.NestedString(got.Object, "status", "phase"); phase != "Healthy" {
		t.Fatalf("status lost: %v", got.Object)
	}
}

// appearsOnFirstCheck is a client for which the object shows up between the exists check and the create.
type appearsOnFirstCheck struct {
	*MockClient
	appeared bool
}

func (c *appearsOnFirstCheck) CRDExists(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string) (bool, error) {
	if !c.appeared {
		c.appeared = true
		c.MockClient.CRDs[namespace+"/"+name] = scheduleObject("someone else")
		return false, nil
	}
	return c.MockClient.CRDExists(ctx, gvr, namespace, name)
}

func TestUpsertCRD_ReadsAgainWhenTheObjectAppearsBeforeTheCreate(t *testing.T) {
	m := NewMockClient()
	m.StrictCRDUpdates = true
	client := &appearsOnFirstCheck{MockClient: m}
	if err := UpsertCRD(context.Background(), client, CNPGScheduledBackupGVR, "ns", scheduleObject("mine")); err != nil {
		t.Fatalf("a create that lost the race must read again: %v", err)
	}
	if storedSchedule(m) != "mine" {
		t.Fatalf("stored %q", storedSchedule(m))
	}
}

func TestIsCustomResourceNamesTheBuiltInGroups(t *testing.T) {
	builtIn := []string{"", "apps", "batch", "policy", "autoscaling", "networking.k8s.io", "rbac.authorization.k8s.io", "storage.k8s.io", "coordination.k8s.io", "discovery.k8s.io"}
	custom := []string{"postgresql.cnpg.io", "cert-manager.io", "moco.cybozu.com", "apiextensions.k8s.io", "gateway.networking.k8s.io", "snapshot.storage.k8s.io"}
	for _, group := range builtIn {
		if isCustomResource(schema.GroupVersionResource{Group: group}) {
			t.Errorf("%q is built in", group)
		}
	}
	for _, group := range custom {
		if !isCustomResource(schema.GroupVersionResource{Group: group}) {
			t.Errorf("%q needs a version", group)
		}
	}
}

func TestBuiltInGroupsAreExactlyTheOnesPinned(t *testing.T) {
	if len(builtInGroups) != 10 {
		t.Fatalf("%d built-in groups: a group added here needs a line in TestIsCustomResourceNamesTheBuiltInGroups", len(builtInGroups))
	}
}

// refusesToCreate is a client whose create is refused as invalid, and that never holds the object.
type refusesToCreate struct {
	*MockClient
	creates int
}

func (c *refusesToCreate) ApplyCRD(_ context.Context, gvr schema.GroupVersionResource, _ string, obj *unstructured.Unstructured) error {
	c.creates++
	return apierrors.NewInvalid(gvr.GroupVersion().WithKind("ScheduledBackup").GroupKind(), obj.GetName(), nil)
}

func TestUpsertCRD_AValidationRefusalIsReturnedAsItIs(t *testing.T) {
	client := &refusesToCreate{MockClient: NewMockClient()}
	err := UpsertCRD(context.Background(), client, CNPGScheduledBackupGVR, "ns", scheduleObject("bad"))
	if !apierrors.IsInvalid(err) || apierrors.IsConflict(err) {
		t.Fatalf("a real refusal must come back as invalid, got %v", err)
	}
	if client.creates != 1 {
		t.Fatalf("a refusal was retried %d times", client.creates)
	}
}
