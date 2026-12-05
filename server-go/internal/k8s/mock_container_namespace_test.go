package k8s

import (
	"context"
	"errors"
	"testing"
)

// The mock must label container and database namespaces like the real client, so tests that
// read those labels see what production writes, and it must refuse what the real client refuses.
func TestMockClient_ContainerNamespacesCarryTheContainerLabel(t *testing.T) {
	create := map[string]func(*MockClient, string, string, string) error{
		"database": func(m *MockClient, n, o, c string) error {
			return m.CreateDatabaseNamespace(context.Background(), n, o, c)
		},
		"container": func(m *MockClient, n, o, c string) error {
			return m.CreateContainerNamespace(context.Background(), n, o, c)
		},
	}
	for kind, createNamespace := range create {
		t.Run(kind+" namespace is labelled", func(t *testing.T) {
			m := NewMockClient()
			if err := createNamespace(m, "org1-ns", "org1", "prj-aaaaaaaaaaaa"); err != nil {
				t.Fatalf("create: %v", err)
			}
			if !m.Namespaces["org1-ns"] {
				t.Fatal("namespace not recorded")
			}
			if got := m.NamespaceLabels["org1-ns"][ContainerLabelKey]; got != "prj-aaaaaaaaaaaa" {
				t.Fatalf("container label = %q, want prj-aaaaaaaaaaaa", got)
			}
		})
		t.Run(kind+" namespace refuses a bad container id", func(t *testing.T) {
			m := NewMockClient()
			if err := createNamespace(m, "org1-ns", "org1", "Not A Valid Id!"); !errors.Is(err, ErrContainerRequired) {
				t.Fatalf("err = %v, want ErrContainerRequired", err)
			}
			if m.Namespaces["org1-ns"] {
				t.Fatal("a refused namespace was recorded")
			}
		})
		t.Run(kind+" namespace returns the injected error", func(t *testing.T) {
			m := NewMockClient()
			boom := errors.New("boom")
			m.NamespaceError = boom
			if err := createNamespace(m, "org1-ns", "org1", "prj-aaaaaaaaaaaa"); !errors.Is(err, boom) {
				t.Fatalf("err = %v, want the injected error", err)
			}
			if m.Namespaces["org1-ns"] {
				t.Fatal("a failed namespace was recorded")
			}
		})
	}
}
