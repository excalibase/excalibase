package k8s

import (
	"context"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
)

// EXC-1202: a change the platform makes to a database is noted on it, so the restart it causes is not read
// as the database being down.
func TestUpdatingADatabaseClusterNotesWhenItWasChanged(t *testing.T) {
	cluster := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "postgresql.cnpg.io/v1", "kind": "Cluster",
		"metadata": map[string]any{"name": "pg", "namespace": "ns"},
		"spec":     map[string]any{"instances": int64(1)},
	}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{CNPGClusterGVR: "ClusterList"}, cluster)
	client := &Client{dynamicClient: dyn}
	ctx := context.Background()
	read := func() *unstructured.Unstructured {
		live, err := client.GetCRD(ctx, CNPGClusterGVR, "ns", "pg")
		if err != nil {
			t.Fatal(err)
		}
		return live
	}
	update := func(obj *unstructured.Unstructured) {
		if err := client.UpdateCRD(ctx, CNPGClusterGVR, "ns", obj); err != nil {
			t.Fatal(err)
		}
	}

	labelled := read()
	labelled.SetLabels(map[string]string{"a": "b"})
	update(labelled)
	if !ClusterChangedAt(read()).IsZero() {
		t.Fatal("a label restarts nothing")
	}

	resized := read()
	if err := unstructured.SetNestedField(resized.Object, int64(3), "spec", "instances"); err != nil {
		t.Fatal(err)
	}
	before := time.Now().Add(-time.Second)
	update(resized)
	if at := ClusterChangedAt(read()); at.Before(before) {
		t.Fatalf("changed at %v", at)
	}
	if !ClusterChangedAt(resized).IsZero() {
		t.Fatal("the caller's object was changed")
	}
}

// EXC-1241: CloudNativePG reloads the login rules and reconciles the roles in a running database, so none of
// them may start the wait during which "no copy up" is not counted.
func TestAChangeThatRestartsNothingIsNotNoted(t *testing.T) {
	cluster := func() *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "postgresql.cnpg.io/v1", "kind": "Cluster",
			"metadata": map[string]any{"name": "pg", "namespace": "ns"},
			"spec": map[string]any{"instances": int64(1), "postgresql": map[string]any{
				"pg_hba": []any{"host all all all scram-sha-256"}, "parameters": map[string]any{"max_connections": "60"}}},
		}}
	}
	for name, c := range map[string]struct {
		value []string
		noted bool
		set   any
	}{
		"login rules":      {value: []string{"spec", "postgresql", "pg_hba"}, set: []any{"hostssl all all all scram-sha-256"}},
		"name map":         {value: []string{"spec", "postgresql", "pg_ident"}, set: []any{"gateway postgres shop"}},
		"roles":            {value: []string{"spec", "managed", "roles"}, set: []any{map[string]any{"name": "reader"}}},
		"certificate name": {value: []string{"spec", "certificates", "serverAltDNSNames"}, set: []any{"db.example.test"}},
		"disk":             {value: []string{"spec", "storage", "size"}, set: "6Gi"},
		// Adding a WAL volume to a cluster without one restarts it.
		"WAL disk":         {value: []string{"spec", "walStorage", "size"}, set: "2Gi", noted: true},
		"reloaded setting": {value: []string{"spec", "postgresql", "parameters", "work_mem"}, set: "8MB"},
		"archive timeout":  {value: []string{"spec", "postgresql", "parameters", "archive_timeout"}, set: "5min"},
		"a preloaded one":  {value: []string{"spec", "postgresql", "parameters", "pgaudit.log"}, set: "ddl", noted: true},
		"a parameter":      {value: []string{"spec", "postgresql", "parameters", "max_connections"}, set: "100", noted: true},
		"the database":     {value: []string{"spec", "imageName"}, set: "postgres:18", noted: true},
	} {
		live := cluster()
		client := &Client{dynamicClient: dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
			map[schema.GroupVersionResource]string{CNPGClusterGVR: "ClusterList"}, live.DeepCopy())}
		if err := unstructured.SetNestedField(live.Object, c.set, c.value...); err != nil {
			t.Fatal(err)
		}
		written := client.noteChange(context.Background(), CNPGClusterGVR, "ns", live)
		if got := !ClusterChangedAt(written).IsZero(); got != c.noted {
			t.Errorf("%s: noted %v, want %v", name, got, c.noted)
		}
	}
}
