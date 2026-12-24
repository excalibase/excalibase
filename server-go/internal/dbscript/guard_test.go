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

// scriptFeeders are the calls that hand a database shell its input on stdin.
var scriptFeeders = []string{"ExecInPodStdin", "ExecInContainerStdin", "mysqlBatch", "podQuery"}

// unmarked are the functions that feed a shell without this package, each with why half a script cannot pass there.
const (
	needsAnswer = "the caller requires an answer the last statement prints, so an empty one is an error"
	writeStop   = "every step of the write stop requires its t, 0 or 1"
	viaCallers  = "transport: endMySQLSessions runs its scripts through dbscript; other callers are listed by their own reasons"
	// Not proved: the single host and settings writers, where only the exit code is looked at.
	exitCodeOnly = "NOT MOVED YET: only the exit code is checked (single-host provisioning and settings)"
)

var unmarked = map[string]string{
	"hostmonitor/database.go:probePostgres":                        needsAnswer,
	"hostmonitor/database.go:probeMySQL":                           needsAnswer,
	"service/host_mysql_binlog_ship.go:commitState":                needsAnswer,
	"service/host_mysql_ship.go:serverID":                          needsAnswer,
	"service/host_mysql_ship.go:closedBinlogs":                     needsAnswer,
	"service/host_mysql_ship.go:flush":                             needsAnswer,
	"service/mysql_binlog_ship.go:commitStateOn":                   needsAnswer,
	"service/mysql_binlog_ship.go:shipClosed":                      needsAnswer,
	"service/mysql_binlog_ship.go:flushSource":                     needsAnswer,
	"service/documentdb_users_peer.go:waitForPeerLine":             needsAnswer,
	"service/replica_reader_refile.go:sourceWritePosition":         needsAnswer,
	"service/performance.go:readStatements":                        needsAnswer,
	"service/metrics_mysql_size.go:probeMySQLSize":                 needsAnswer,
	"service/idle_pause_postgres_activity.go:read":                 needsAnswer,
	"service/backup_adapter_docker_retention.go:noteStartSegment":  needsAnswer,
	"service/backup_adapter_mysql_write_stop.go:waitForReplicas":   writeStop,
	"service/backup_adapter_mysql_write_stop.go:primaryBatch":      writeStop,
	"service/backup_adapter_host_mysql_write_stop.go:rootBatch":    writeStop,
	"service/backup_adapter_docker_write_stop.go:containerSQL":     writeStop,
	"service/backup_adapter_k8s_write_stop.go:primarySQL":          writeStop,
	"service/session_end.go:endClusterRoleSessions":                "the primary is asked for its write position after the ending; replicas go through podPsql",
	"service/role_sql_run.go:roleSQLExecer":                        "role scripts end with their own marker, which runSuperuserRoleSQL requires; probes need t or f",
	"service/major_upgrade_k8s.go:Preflight":                       "the preflight script ends with its own marker; after-upgrade steps only warn",
	"service/major_upgrade_docker.go:runScript":                    "the preflight script ends with its own marker; after-upgrade steps only warn",
	"service/credential_rotation.go:alterRolePassword":             "the new password is proved by signing in with it",
	"provisioner/mysql_sessions.go:podQuery":                       viaCallers,
	"provisioner/mysql_sessions.go:EndUserSessions":                viaCallers,
	"provisioner/docker_mysql_sql.go:run":                          viaCallers,
	"provisioner/docker_postgresql_memory_guard.go:SetMemoryGuard": exitCodeOnly,
	"provisioner/docker_postgresql_log_login.go:SetLogLinePrefix":  exitCodeOnly,
	"provisioner/docker_postgresql_archive.go:SetArchiveTimeout":   exitCodeOnly,
	"provisioner/docker_documentdb.go:bootstrapDocumentDB":         exitCodeOnly,
	"provisioner/docker_owner.go:createOwner":                      exitCodeOnly,
	"provisioner/docker_owner.go:rejectSuperuserOverNetwork":       exitCodeOnly,
	"provisioner/docker_query_stats.go:maintenancePsql":            exitCodeOnly,
	"service/performance.go:execSQL":                               exitCodeOnly,
	"service/platform_extensions.go:runExtensionStatement":         exitCodeOnly,
	"service/provisioning_in_place.go:ReapplyCredentials":          exitCodeOnly,
	"service/major_upgrade_k8s.go:AfterSteps":                      exitCodeOnly,
}

// psql and mysql exit 0 on half a script (EXC-1283), so a new one goes through Psql or MySQL, or says here how it
// knows the script ran to its end.
func TestEveryScriptFedToADatabaseShellProvesItEnded(t *testing.T) {
	found := unmarkedFeeders(t)
	for name := range found {
		if unmarked[name] == "" {
			t.Errorf("%s feeds a database shell on stdin without dbscript.Psql or dbscript.MySQL", name)
		}
	}
	for name := range unmarked {
		if !found[name] {
			t.Errorf("%s is listed but feeds no shell without dbscript any more: take it out", name)
		}
	}
}

// unmarkedFeeders are "dir/file.go:function" for each function that feeds a shell and never uses dbscript. The
// transports themselves and the test doubles are not callers.
func unmarkedFeeders(t *testing.T) map[string]bool {
	t.Helper()
	found := map[string]bool{}
	err := filepath.WalkDir("..", func(path string, entry fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case entry.IsDir() && slices.Contains([]string{"k8s", "docker", "testutil"}, entry.Name()):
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
		if ok && function.Body != nil && feedsUnmarked(function.Body) {
			found[filepath.ToSlash(strings.TrimPrefix(path, "../"))+":"+function.Name.Name] = true
		}
	}
	return nil
}

func feedsUnmarked(body *ast.BlockStmt) bool {
	feeds, marked := false, false
	ast.Inspect(body, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.CallExpr:
			selector, ok := n.Fun.(*ast.SelectorExpr)
			feeds = feeds || ok && slices.Contains(scriptFeeders, selector.Sel.Name)
		case *ast.SelectorExpr:
			pkg, ok := n.X.(*ast.Ident)
			marked = marked || ok && pkg.Name == "dbscript"
		}
		return true
	})
	return feeds && !marked
}
