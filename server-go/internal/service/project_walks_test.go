package service

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func listsAllProjects(body *ast.BlockStmt) bool {
	lists := false
	ast.Inspect(body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && len(call.Args) == 0 {
			sel, ok := call.Fun.(*ast.SelectorExpr)
			lists = lists || ok && sel.Sel.Name == "FindAll"
		}
		return true
	})
	return lists
}

// walksOfFile names the functions of one file that list all projects.
func walksOfFile(t *testing.T, name string) []string {
	t.Helper()
	source, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), name, source, 0)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil && listsAllProjects(fn.Body) {
			found = append(found, filepath.Base(name)+" "+fn.Name.Name)
		}
	}
	return found
}

// projectWalks reads the package and names every function that lists all projects.
func projectWalks(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, name := range files {
		if !strings.HasSuffix(name, "_test.go") {
			found = append(found, walksOfFile(t, name)...)
		}
	}
	slices.Sort(found)
	return slices.Compact(found)
}

// knownProjectWalks were looked at for EXC-1377. A new one stands behind a frozen project unless each project has a
// limit of its own: give it one, then add it here.
var knownProjectWalks = []string{
	"app_blue_green.go RetireExpiredStandbys",
	"app_canary_sweep.go SweepCanaries",
	"app_disk.go EnforceDiskCaps",
	"app_free_limits.go enforceAppLimits",
	"app_namespace_quota.go SyncAllProjectQuotas",
	"archive_timeout_reconcile.go ReconcileArchiveTimeouts",
	"archive_timeout_reconcile.go reconcileHostArchiveTimeouts",
	"asked_disks.go AskedDisks",
	"backup_credential_expiry.go beginCycle",
	"backup_credential_renewal.go listProjects",
	"backup_overdue_alert.go Sample",
	"backup_record_sync.go SyncAll",
	"backup_retention.go PurgeExpiredBackups",
	"cluster_copies.go RequireOrgCopiesWithin",
	"container_database_restore_add.go RecoverInterruptedHeldRestores",
	"container_database_settle.go RecoverInterruptedContainerAdds",
	"copies_reconcile.go ReconcileOnce",
	"crash_guard.go Sweep",
	"customer_disk_notice.go ProjectsOfNamespaces",
	"db_endpoint_every_node.go ResyncPublicServices",
	"deletion_grace.go RunDueDeletions",
	"disk_guard.go Sample",
	"documentdb_engine_record.go BackfillDocumentEngineRecords",
	"documentdb_gateway_watch.go RefreshDocumentDBGateways",
	"helper_database.go ReconcileHelperDatabases",
	"host_log_login_reconcile.go ReconcileHostLogLogins",
	"host_mysql_sweep.go Sweep",
	"host_postgres_wal_sweep.go Sweep",
	"idle_pause_scheduler.go RunOnce",
	"interrupted_work.go look",
	"log_retention.go SyncLogPlans",
	"maintenance_updater.go Tick",
	"memory_guard_reconcile.go ReconcileMemoryGuards",
	"metrics_sampler.go SampleAll",
	"mysql_backup_schedule_sweep.go Sweep",
	"mysql_backup_wait_sweep.go Sweep",
	"mysql_binlog_tail.go Sweep",
	"mysql_copies_filling.go ProjectsFillingCopies",
	"mysql_disk_guard.go sample",
	"mysql_statement_budget_sweep.go Sweep",
	"mysql_tls_maintenance.go MaintainMySQLTLS",
	"mysql_version_reconcile.go ReconcileMySQLVersions",
	"pause_announce.go AnnounceRecent",
	"paused_backups_reconcile.go ReconcilePausedBackups",
	"platform_schema_reconcile.go ReconcileProjectRoles",
	"pod_slots.go podsOfOtherResumes",
	"provisioning.go GetAllInstances",
	"provisioning_create_recovery.go RecoverInterruptedCreates",
	"provisioning_database.go RecoverInterruptedDatabaseAdds",
	"provisioning_org_list.go InstancesOfOrgs",
	"provisioning_rollback_retry.go RetryFailedRollbacks",
	"public_cert_reconcile.go ReconcilePublicCertNames",
	"read_replica_recovery.go RecoverInterruptedReplicas",
	"replica_promote_resume.go markedPromotions",
	"replica_receiving_monitor.go Sample",
	"request_metrics.go knownProjects",
	"restore_in_place_recovery.go RecoverInterruptedInPlaceRestores",
	"role_cert_renewal.go RenewDue",
	"smart_shutdown_reconcile.go ReconcileSmartShutdown",
	"wal_archive_monitor.go ActiveProjectIDs",
	"wal_archive_monitor.go PausedNamespaces",
	"wal_archive_monitor.go ProjectNamespaces",
	"watcher_image_reconcile.go Reconcile",
}

func TestEveryWalkOverAllProjectsIsKnown(t *testing.T) {
	for _, walk := range projectWalks(t, ".") {
		if !slices.Contains(knownProjectWalks, walk) {
			t.Errorf("%s walks over all projects: does one frozen project stop the others behind it?", walk)
		}
	}
}
