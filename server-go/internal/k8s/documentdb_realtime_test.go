package k8s

import (
	"reflect"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
)

func realtimeOpts() PostgreSQLClusterOpts {
	opts := documentDBOpts("owner_doc")
	opts.DocumentDBRealtime = true
	return opts
}

// The initdb job installs the trigger before any pod, so no collection is
// ever created without a whole old image.
func TestDocumentDBRealtimeClusterRunsTheRealtimeSQLAtInitdb(t *testing.T) {
	want := append(config.DocumentDBBootstrapSQL(), config.DocumentDBRealtimeSQL()...)
	if got := postInitSQL(initdbSection(t, realtimeOpts())); !reflect.DeepEqual(got, want) {
		t.Fatalf("postInitSQL = %v, want the bootstrap then the realtime SQL", got)
	}
}

func TestDocumentDBRealtimeClusterDecodesLogically(t *testing.T) {
	params := clusterParameters(t, realtimeOpts())
	for _, setting := range config.DocumentDBRealtimeSettings() {
		if params[setting.Name] != setting.Value {
			t.Errorf("%s = %v, want %q", setting.Name, params[setting.Name], setting.Value)
		}
	}
}

func TestDocumentDBRealtimeSettingsWinOverTheTenants(t *testing.T) {
	opts := realtimeOpts()
	opts.Parameters = map[string]string{"wal_level": "minimal", "max_replication_slots": "1"}
	params := clusterParameters(t, opts)
	if params["wal_level"] != "logical" || params["max_replication_slots"] != "32" {
		t.Fatalf("tenant parameters won: %v", params)
	}
}

func TestRealtimeChangesNothingOnAClusterWithoutDocumentDB(t *testing.T) {
	opts := realtimeOpts()
	opts.DocumentDB = false
	if got := postInitSQL(initdbSection(t, opts)); len(got) != 0 {
		t.Fatalf("a project without DocumentDB ran realtime SQL: %v", got)
	}
	if _, set := clusterParameters(t, opts)["max_replication_slots"]; set {
		t.Fatal("a project without DocumentDB got the realtime settings")
	}
}

func TestDocumentDBClusterWithoutRealtimeIsUnchanged(t *testing.T) {
	opts := documentDBOpts("owner_doc")
	if got := postInitSQL(initdbSection(t, opts)); !reflect.DeepEqual(got, config.DocumentDBBootstrapSQL()) {
		t.Fatalf("postInitSQL = %v", got)
	}
	params := clusterParameters(t, opts)
	for _, setting := range config.DocumentDBRealtimeSettings() {
		if _, set := params[setting.Name]; set {
			t.Errorf("%s set with realtime off", setting.Name)
		}
	}
}
