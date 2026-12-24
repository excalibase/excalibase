package k8s

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func walParallel(t *testing.T, store *unstructured.Unstructured) int64 {
	t.Helper()
	n, _, err := unstructured.NestedInt64(store.Object, "spec", "configuration", "wal", "maxParallel")
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestBackupObjectStoreUploadsEightLogFilesAtOnce(t *testing.T) {
	store, err := BuildBackupObjectStore("p", "ns", ObjectStoreOpts{Bucket: "b", SecretName: "s"}, 7)
	if err != nil {
		t.Fatal(err)
	}
	if got := walParallel(t, store); got != 8 {
		t.Fatalf("maxParallel = %d, want 8", got)
	}
}

func TestWithParallelWALUploadsRaisesAnOlderStoreAndKeepsTheRest(t *testing.T) {
	current, err := BuildBackupObjectStore("p", "ns", ObjectStoreOpts{Bucket: "b", SecretName: "s"}, 7)
	if err != nil {
		t.Fatal(err)
	}
	if err := unstructured.SetNestedField(current.Object, int64(2), "spec", "configuration", "wal", "maxParallel"); err != nil {
		t.Fatal(err)
	}

	next, changed, err := WithParallelWALUploads(current)
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v, want a changed copy", changed, err)
	}
	if got := walParallel(t, next); got != 8 {
		t.Errorf("maxParallel = %d, want 8", got)
	}
	if got := walParallel(t, current); got != 2 {
		t.Errorf("the store passed in was modified: %d", got)
	}
	compression, _, _ := unstructured.NestedString(next.Object, "spec", "configuration", "wal", "compression")
	retention, _, _ := unstructured.NestedString(next.Object, "spec", "retentionPolicy")
	if compression != "gzip" || retention != "7d" {
		t.Errorf("compression %q retention %q, want them kept", compression, retention)
	}
}

func TestWithParallelWALUploadsLeavesACurrentStoreAlone(t *testing.T) {
	current, err := BuildBackupObjectStore("p", "ns", ObjectStoreOpts{Bucket: "b", SecretName: "s"}, 7)
	if err != nil {
		t.Fatal(err)
	}
	if _, changed, err := WithParallelWALUploads(current); err != nil || changed {
		t.Fatalf("changed=%v err=%v, want no change", changed, err)
	}
}
