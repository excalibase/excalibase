package k8s

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
)

// EXC-1244: the change logs the platform makes MySQL write are kept small on a small disk.
func TestMySQLSettingsKeepOurLogsSmall(t *testing.T) {
	cases := []struct {
		disk, redo string
	}{{"5Gi", "268435456"}, {"10Gi", "268435456"}, {"11Gi", ""}, {"50Gi", ""}}
	for _, tc := range cases {
		settings, err := MySQLSettings(config.TierConfig{Instances: 1, StorageSize: tc.disk, Memory: "1Gi", CPU: "0.5"})
		if err != nil {
			t.Fatalf("%s: %v", tc.disk, err)
		}
		if got := settings["innodb_redo_log_capacity"]; got != tc.redo {
			t.Errorf("%s: redo capacity %q, want %q", tc.disk, got, tc.redo)
		}
	}
}

// EXC-1260: where the platform removes binary logs itself, MySQL must never expire one on its own.
func TestMySQLConfigLeavesBinlogRemovalToThePlatform(t *testing.T) {
	data := func(keep bool) map[string]interface{} {
		opts := mysqlOpts(standardPlan)
		opts.KeepServerExpiry = keep
		config, err := BuildMySQLConfig(opts)
		if err != nil {
			t.Fatal(err)
		}
		return config.Object["data"].(map[string]interface{})
	}
	purged := data(false)
	if purged["binlog_expire_logs_seconds"] != "0" || purged["max_binlog_size"] != "134217728" {
		t.Errorf("new database: expiry %v, file size %v", purged["binlog_expire_logs_seconds"], purged["max_binlog_size"])
	}
	older := data(true)
	if _, set := older["binlog_expire_logs_seconds"]; set {
		t.Errorf("an older database expires at %v; nothing purges it, so MySQL's own default stays", older["binlog_expire_logs_seconds"])
	}
}

func TestWithMySQLDiskAsksForTheNewSizeAndKeepsTheRest(t *testing.T) {
	cluster, err := BuildMySQLCluster(mysqlOpts(standardPlan))
	if err != nil {
		t.Fatal(err)
	}
	grown, err := WithMySQLDisk(cluster, "100Gi")
	if err != nil {
		t.Fatal(err)
	}
	disk, err := MySQLClusterDisk(grown)
	before, _ := MySQLClusterDisk(cluster)
	class, _ := mysqlStorageClass(grown)
	wantClass, _ := mysqlStorageClass(cluster)
	if err != nil || disk.String() != "112Gi" || before.String() == "112Gi" || class != wantClass {
		t.Fatalf("disk %s (source %s), class %q: %v", disk.String(), before.String(), class, err)
	}
}
