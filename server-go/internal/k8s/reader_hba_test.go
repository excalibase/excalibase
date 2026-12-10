package k8s

import (
	"errors"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func clusterWithReaderHBA(t *testing.T, lines ...string) *unstructured.Unstructured {
	t.Helper()
	cluster := &unstructured.Unstructured{Object: map[string]interface{}{}}
	if err := unstructured.SetNestedStringSlice(cluster.Object, lines, "spec", "postgresql", "pg_hba"); err != nil {
		t.Fatal(err)
	}
	return cluster
}

func TestEnsureReaderLoginAdmitsTheReaderWithTheAppLinesConnectionType(t *testing.T) {
	for _, connType := range []string{"hostssl", "host"} {
		cluster := clusterWithReaderHBA(t, "hostssl all x all cert", connType+" all app all scram-sha-256", "hostssl all all all reject")
		changed, err := EnsureReaderLogin(cluster, "app")
		got := hbaOf(t, cluster)
		if err != nil || !changed || len(got) != 5 || got[2] != connType+" app +excalibase_reader all scram-sha-256" ||
			got[3] != "host all +excalibase_reader all reject" || got[4] != "hostssl all all all reject" {
			t.Errorf("%s: changed %v err %v lines %v", connType, changed, err, got)
		}
		if again, err := EnsureReaderLogin(cluster, "app"); again || err != nil || len(hbaOf(t, cluster)) != 5 {
			t.Errorf("%s: a second call changed %v err %v", connType, again, err)
		}
	}
}

func TestEnsureReaderLoginRefusesAClusterItCannotPlace(t *testing.T) {
	for name, cluster := range map[string]*unstructured.Unstructured{
		"no hba":                     {Object: map[string]interface{}{}},
		"no app line":                clusterWithReaderHBA(t, "hostssl all x all cert"),
		"no app line, a reject only": clusterWithReaderHBA(t, "hostssl all all all reject"),
	} {
		if changed, err := EnsureReaderLogin(cluster, "app"); changed || !errors.Is(err, ErrClusterHasNoHBA) {
			t.Errorf("%s: changed %v err %v", name, changed, err)
		}
	}
}

// A database name pg_hba cannot hold would file a login that never signs in.
func TestEnsureReaderLoginRefusesADatabaseNameItCannotWrite(t *testing.T) {
	cluster := clusterWithReaderHBA(t, "hostssl all app all scram-sha-256")
	if changed, err := EnsureReaderLogin(cluster, "bad name;"); changed || !errors.Is(err, ErrReaderDatabaseName) {
		t.Errorf("changed %v err %v; want the name refused", changed, err)
	}
}

// A cluster rendered before previews read the database names the reader alone, which the preview logins (members of
// it) slip past into postgres and template1: its lines are rewritten to the group form.
func TestEnsureReaderLoginRewritesTheReadersOwnLinesToTheGroupForm(t *testing.T) {
	cluster := clusterWithReaderHBA(t, "hostssl all x all cert", "hostssl all app all scram-sha-256",
		"hostssl app excalibase_reader all scram-sha-256", "host all excalibase_reader all reject", "hostssl all all all reject")
	changed, err := EnsureReaderLogin(cluster, "app")
	got := hbaOf(t, cluster)
	if err != nil || !changed || len(got) != 5 || got[2] != "hostssl app +excalibase_reader all scram-sha-256" || got[3] != "host all +excalibase_reader all reject" {
		t.Fatalf("changed %v err %v lines %v", changed, err, got)
	}
	if again, err := EnsureReaderLogin(cluster, "app"); again || err != nil {
		t.Fatalf("a second call changed %v err %v", again, err)
	}
}
