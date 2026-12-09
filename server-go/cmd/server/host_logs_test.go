package main

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/hostlogs"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/locktest"
)

// cursorTables stands in for the platform store's cursor table.
type cursorTables struct{ storage.PlatformStore }

// LeaderLock is the shared leadership session a real store hands out.
func (cursorTables) LeaderLock(int64) storage.LeaderLock { return service.AlwaysLeader{} }

func (cursorTables) HostLogCursors(context.Context) (map[string]int64, error) { return nil, nil }
func (cursorTables) SaveHostLogCursor(context.Context, string, string, int64) error {
	return nil
}
func (cursorTables) PruneHostLogCursors(context.Context, []string) error { return nil }
func (cursorTables) HostLogBudgetUse(context.Context, string, string) (int64, bool, error) {
	return 0, false, nil
}
func (cursorTables) AddHostLogBudgetUse(context.Context, string, string, int64, bool) error {
	return nil
}
func (cursorTables) PruneHostLogBudget(context.Context, string) error { return nil }

var (
	_ hostlogs.Cursors     = cursorTables{}
	_ hostlogs.BudgetStore = cursorTables{}
)

// onlyCursors has the cursor table and not the budget one.
type onlyCursors struct{ storage.PlatformStore }

func (onlyCursors) HostLogCursors(context.Context) (map[string]int64, error) { return nil, nil }
func (onlyCursors) SaveHostLogCursor(context.Context, string, string, int64) error {
	return nil
}
func (onlyCursors) PruneHostLogCursors(context.Context, []string) error { return nil }

// EXC-672: the shipper exists only on a single host, with its Loki named.
func TestHostLogShippingStartsOnlyOnASingleHostWithItsLoki(t *testing.T) {
	disk := t.TempDir()
	docker := func(loki string) config.AppConfig {
		return config.AppConfig{ProvisionerMode: "docker", DockerHost: "tcp://engine-proxy:2375",
			HostLogs: config.HostLogs{LokiURL: loki, DailyBytesPerProject: 1 << 20, DiskPath: disk}}
	}
	unreadable := docker("http://loki:3100")
	unreadable.HostLogs.DiskPath = disk + "/missing"
	for name, tc := range map[string]struct {
		cfg    config.AppConfig
		tables storage.PlatformStore
		want   bool
	}{
		"Kubernetes":  {config.AppConfig{HostLogs: config.HostLogs{LokiURL: "http://loki:3100"}}, cursorTables{}, false},
		"no Loki":     {docker(""), cursorTables{}, false},
		"no table":    {docker("http://loki:3100"), nil, false},
		"no budgets":  {docker("http://loki:3100"), onlyCursors{}, false},
		"no disk":     {unreadable, cursorTables{}, false},
		"bad engine":  {config.AppConfig{ProvisionerMode: "docker", DockerHost: "unix:///x", HostLogs: config.HostLogs{LokiURL: "http://loki:3100"}}, cursorTables{}, false},
		"single host": {docker("http://loki:3100"), cursorTables{}, true},
	} {
		store, _ := storage.NewFileSystemStore(t.TempDir())
		svc := service.NewProvisioningService(store, provisioner.NewFactory(), nil)
		shipper := wireHostLogs(hostLogDeps{cfg: tc.cfg, sqlStore: tc.tables, instances: store, provisioning: svc})
		if (shipper != nil) != tc.want {
			t.Errorf("%s: shipper built = %v", name, shipper != nil)
		}
	}
}

// EXC-678: deletion goes to the chart's Loki on Kubernetes and to the bundled
// one on a single host that has it; nowhere otherwise.
func TestLogDeletionLokiURL(t *testing.T) {
	hostLogs := config.HostLogs{LokiURL: "http://loki:3100"}
	for name, tc := range map[string]struct {
		cfg  config.AppConfig
		want string
	}{
		"kubernetes":            {config.AppConfig{LokiURL: "http://loki.ns.svc:3100"}, "http://loki.ns.svc:3100"},
		"single host, logs on":  {config.AppConfig{ProvisionerMode: "docker", HostLogs: hostLogs}, "http://loki:3100"},
		"single host, no Loki":  {config.AppConfig{ProvisionerMode: "docker"}, ""},
		"kubernetes, host Loki": {config.AppConfig{HostLogs: hostLogs}, ""},
	} {
		if got := logDeletionLokiURL(tc.cfg); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

// held is a store whose leader key another replica already holds.
type heldLeader struct {
	cursorTables
	source *locktest.Source
}

func (h heldLeader) LeaderLock(key int64) storage.LeaderLock { return h.source.Lock(key) }

// EXC-914: the shipper wireHostLogs builds follows nothing while another
// replica leads. With no leader wired it would fail the scan instead (the
// engine is unreachable in this test, so a shipper that led would fail too, and
// one with no leader says so first).
func TestTheHostLogShipperLeadsOnItsOwnKey(t *testing.T) {
	disk := t.TempDir()
	cfg := config.AppConfig{ProvisionerMode: "docker", DockerHost: "tcp://engine-proxy:2375",
		HostLogs: config.HostLogs{LokiURL: "http://loki:3100", DailyBytesPerProject: 1 << 20, DiskPath: disk}}
	locks := locktest.NewSource()
	held, got, err := locks.Lock(hostLogsLockID).Acquire(context.Background())
	if err != nil || !got {
		t.Fatal("could not take the key for the other replica")
	}
	defer func() { _ = held.Release(context.Background()) }()
	store, _ := storage.NewFileSystemStore(t.TempDir())
	svc := service.NewProvisioningService(store, provisioner.NewFactory(), nil)
	shipper := wireHostLogs(hostLogDeps{cfg: cfg, sqlStore: heldLeader{source: locks}, instances: store, provisioning: svc})
	if shipper == nil {
		t.Fatal("no shipper")
	}
	if err := shipper.Scan(context.Background(), false); err != nil {
		t.Fatalf("a shipper behind another replica's lead scanned: %v", err)
	}
}
