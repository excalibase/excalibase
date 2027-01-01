package dbscript

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// scriptFeeders are the calls that hand a database shell its input on stdin, and the calls that give out a runner
// which does so without a marker: whoever takes one has to mark its own scripts.
var scriptFeeders = []string{"ExecInPodStdin", "ExecInContainerStdin", "mysqlBatch", "podQuery",
	"containerSQL", "primarySQL", "rootBatch", "primaryBatch", "roleSQLExecer"}

const (
	needsAnswer  = "the caller requires an answer the last statement prints, so an empty one is an error"
	writeStop    = "every step of the write stop requires its t, 0 or 1"
	runner       = "a runner: the calls that take it are judged"
	roleSQL      = "role scripts end with their own marker, which runSuperuserRoleSQL requires; probes need their answer"
	argument     = "the statement is a -c argument and stdin is empty"
	wholeCommand = "the whole script is the command's -c argument and stdin is empty, so it cannot arrive cut short"
	marked       = "mysqlBatch ends every batch with its own marker and refuses an answer without it"
	readAgain    = "a read before a change: a lost answer is read again by the next pass, and the change itself is marked"
)

// unmarked are the calls that feed a shell outside this package, as "file:function:callee", each with why half a
// script cannot pass there: no access, data or "saved" message depends on the exit code alone.
var unmarked = map[string]string{
	"hostmonitor/database.go:lookAtFull:ExecInContainerStdin":                           wholeCommand,
	"hostmonitor/database.go:probeMySQL:ExecInContainerStdin":                           needsAnswer,
	"hostmonitor/database.go:probePostgres:ExecInContainerStdin":                        needsAnswer,
	"service/backup_adapter_docker_retention.go:noteStartSegment:ExecInContainerStdin":  needsAnswer,
	"service/documentdb_users_peer.go:waitForPeerLine:ExecInPodStdin":                   needsAnswer,
	"service/host_mysql_binlog_ship.go:commitState:ExecInContainerStdin":                needsAnswer,
	"service/host_mysql_ship.go:closedBinlogs:ExecInContainerStdin":                     needsAnswer,
	"service/host_mysql_ship.go:flush:ExecInContainerStdin":                             needsAnswer,
	"service/host_mysql_ship.go:serverID:ExecInContainerStdin":                          needsAnswer,
	"service/idle_pause_postgres_activity.go:read:ExecInContainerStdin":                 needsAnswer,
	"service/idle_pause_postgres_activity.go:read:ExecInPodStdin":                       needsAnswer,
	"service/metrics_mysql_size.go:probeMySQLSize:ExecInPodStdin":                       needsAnswer,
	"service/mysql_binlog_ship.go:commitStateOn:mysqlBatch":                             needsAnswer,
	"service/mysql_binlog_ship.go:flushSource:mysqlBatch":                               needsAnswer,
	"service/mysql_binlog_ship.go:shipClosed:mysqlBatch":                                needsAnswer,
	"service/replica_reader_refile.go:sourceWritePosition:ExecInPodStdin":               needsAnswer,
	"provisioner/mysql_sessions.go:EndUserSessions:podQuery":                            needsAnswer,
	"service/backup_adapter_docker_admit.go:AdmitCustomers:containerSQL":                writeStop,
	"service/backup_adapter_docker_in_place.go:retireContainer:containerSQL":            needsAnswer,
	"service/restore_admit.go:seeOpen:primarySQL":                                       writeStop,
	"service/backup_adapter_docker_write_stop.go:StopWrites:containerSQL":               writeStop,
	"service/backup_adapter_docker_write_stop.go:ResumeWrites:containerSQL":             writeStop,
	"service/backup_adapter_host_mysql_write_stop.go:StopWrites:rootBatch":              writeStop,
	"service/backup_adapter_host_mysql_write_stop.go:ResumeWrites:rootBatch":            writeStop,
	"service/backup_adapter_k8s_write_stop.go:StopWrites:primarySQL":                    writeStop,
	"service/backup_adapter_k8s_write_stop.go:ResumeWrites:primarySQL":                  writeStop,
	"service/backup_adapter_mysql_offline.go:primaryToClose:primaryBatch":               marked,
	"service/mysql_replay_open.go:writeToShut:primaryBatch":                             marked,
	"service/backup_adapter_mysql_in_place.go:AdmitCustomers:primaryBatch":              writeStop,
	"service/backup_adapter_mysql_write_stop.go:StopWrites:primaryBatch":                writeStop,
	"service/backup_adapter_mysql_write_stop.go:ResumeWrites:primaryBatch":              writeStop,
	"service/backup_adapter_mysql_write_stop.go:waitForReplicas:mysqlBatch":             writeStop,
	"service/backup_adapter_mysql_write_stop.go:takesWrites:primaryBatch":               marked,
	"provisioner/mysql_sessions.go:podQuery:ExecInPodStdin":                             runner,
	"service/backup_adapter_docker_write_stop.go:containerSQL:ExecInContainerStdin":     runner,
	"service/backup_adapter_host_mysql_write_stop.go:rootBatch:ExecInContainerStdin":    runner,
	"service/backup_adapter_k8s_write_stop.go:primarySQL:ExecInPodStdin":                runner,
	"service/backup_adapter_mysql_write_stop.go:primaryBatch:mysqlBatch":                runner,
	"service/role_sql_run.go:roleSQLExecer:ExecInContainerStdin":                        runner,
	"service/role_sql_run.go:roleSQLExecer:ExecInPodStdin":                              runner,
	"service/helper_database.go:helperExecer:roleSQLExecer":                             runner,
	"service/platform_schema_reconcile.go:reconcileProject:roleSQLExecer":               roleSQL,
	"service/platform_schema_reconcile.go:rolesPending:roleSQLExecer":                   roleSQL,
	"service/preview_database.go:runPreviewRoleSQL:roleSQLExecer":                       roleSQL,
	"service/preview_fence_probe.go:awaitReaderFenceLive:roleSQLExecer":                 roleSQL,
	"service/project_registration.go:execProjectRoleSQL:roleSQLExecer":                  roleSQL,
	"service/reader_login_backfill.go:createPostgresReader:roleSQLExecer":               roleSQL,
	"service/documentdb_realtime.go:documentDBRealtimeSetUp:roleSQLExecer":              argument,
	"service/query_stats_enable.go:primaryPsql:roleSQLExecer":                           argument,
	"service/restore_access.go:postgresAccessBatch:roleSQLExecer":                       argument,
	"service/performance.go:execSQL:ExecInContainerStdin":                               argument,
	"provisioner/docker_postgresql_archive.go:SetArchiveTimeout:ExecInContainerStdin":   readAgain,
	"provisioner/docker_postgresql_log_login.go:SetLogLinePrefix:ExecInContainerStdin":  readAgain,
	"provisioner/docker_postgresql_memory_guard.go:SetMemoryGuard:ExecInContainerStdin": readAgain,
	"service/mysql_disk_guard.go:logins:mysqlBatch":                                     marked,
	"service/mysql_disk_guard.go:unendedIfGivenBack:mysqlBatch":                         marked,
	"service/mysql_disk_guard.go:sessions:mysqlBatch":                                   marked,
	"service/mysql_disk_guard.go:endSessions:mysqlBatch":                                marked,
	"service/mysql_disk_guard.go:giveRights:mysqlBatch":                                 marked,
	"service/mysql_disk_guard.go:takeRights:mysqlBatch":                                 marked,
	"service/mysql_binlog_purge.go:gtidsBefore:mysqlBatch":                              marked,
	"service/mysql_binlog_purge.go:purgePod:mysqlBatch":                                 marked,
	"service/mysql_binlog_purge.go:executedByEveryCopy:mysqlBatch":                      marked,
	"service/mysql_binlog_purge.go:allHold:mysqlBatch":                                  marked,
	"service/mysql_binlog_ship.go:openTail:mysqlBatch":                                  marked,
	"service/mysql_binlog_sweep.go:binlogBytes:mysqlBatch":                              marked,
	"service/mysql_binlog_recheck.go:serverOf:mysqlBatch":                               marked,
	"service/mysql_restore_events.go:awaitEventsBack:mysqlBatch":                        marked,
	"service/mysql_event_states.go:readOffEvents:mysqlBatch":                            marked,
	"service/session_end.go:endClusterRoleSessions:ExecInPodStdin":                      "the primary's write position is read after the ending, and required",
	"service/preview_database.go:fenceReaderGroup:roleSQLExecer":                        "the runner is used inside dbscript.Shell",
	"service/credential_rotation.go:alterRolePassword:ExecInContainerStdin":             "the new password is proved by signing in with it",
	"service/credential_rotation.go:alterRolePassword:ExecInPodStdin":                   "the new password is proved by signing in with it",
	"service/major_upgrade_k8s.go:Preflight:ExecInPodStdin":                             "the script ends with its own marker, which the caller requires",
	"service/major_upgrade_k8s.go:AfterSteps:ExecInPodStdin":                            "statistics after an upgrade: cut means slower queries until autovacuum, and a warning is all it gives",
	"service/performance.go:readStatements:ExecInContainerStdin":                        "a read-only list on a screen",
	"service/performance.go:readStatements:ExecInPodStdin":                              "a read-only list on a screen",
}

// psql, mysql and sh exit 0 on half a script (EXC-1283), so a new call goes inside Psql, MySQL or Shell, or says
// here how it knows the script ran to its end. Each call is judged by itself, not by what else its function does.
func TestEveryScriptFedToADatabaseShellProvesItEnded(t *testing.T) {
	found := unmarkedFeeders(t)
	for name := range found {
		if unmarked[name] == "" {
			t.Errorf("%s feeds a database shell on stdin outside dbscript.Psql, MySQL or Shell", name)
		}
	}
	for name := range unmarked {
		if !found[name] {
			t.Errorf("%s is listed but makes no such call any more: take it out", name)
		}
	}
}

// unmarkedFeeders are the feeder calls that are not inside a dbscript call. The transports' own packages and the
// test doubles are not callers.
func unmarkedFeeders(t *testing.T) map[string]bool {
	t.Helper()
	found := map[string]bool{}
	err := filepath.WalkDir("..", func(path string, entry fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case entry.IsDir() && slices.Contains([]string{"k8s", "docker", "testutil", "dbscript"}, entry.Name()):
			return filepath.SkipDir
		case entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go"):
			return nil
		}
		return collectUnmarked(path, found)
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func collectUnmarked(path string, found map[string]bool) error {
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		return err
	}
	for _, decl := range file.Decls {
		function, ok := decl.(*ast.FuncDecl)
		if !ok || function.Body == nil || returnsARun(function) {
			continue
		}
		for _, callee := range unmarkedCalls(function.Body) {
			found[filepath.ToSlash(strings.TrimPrefix(path, "../"))+":"+function.Name.Name+":"+callee] = true
		}
	}
	return nil
}

// returnsARun says the function makes the transport dbscript runs over.
func returnsARun(function *ast.FuncDecl) bool {
	results := function.Type.Results
	return results != nil && len(results.List) == 1 && isDBScript(results.List[0].Type)
}

func isDBScript(expr ast.Expr) bool {
	selector, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := selector.X.(*ast.Ident)
	return ok && pkg.Name == "dbscript"
}

func unmarkedCalls(body *ast.BlockStmt) []string {
	var calls []string
	ast.Inspect(body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		if isDBScript(call.Fun) {
			return false // what it is given runs under the marker
		}
		name := ""
		switch fun := call.Fun.(type) {
		case *ast.SelectorExpr:
			name = fun.Sel.Name
		case *ast.Ident:
			name = fun.Name
		}
		if slices.Contains(scriptFeeders, name) {
			calls = append(calls, name)
		}
		return true
	})
	return calls
}
