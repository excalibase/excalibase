package main

import (
	"go/ast"
	"strings"
	"testing"
)

// render writes the calls, names and selectors of an expression as source
// text, which is all the wiring below is made of.
func render(expr ast.Expr) string {
	switch node := expr.(type) {
	case *ast.Ident:
		return node.Name
	case *ast.SelectorExpr:
		return render(node.X) + "." + node.Sel.Name
	case *ast.CallExpr:
		args := make([]string, len(node.Args))
		for i, arg := range node.Args {
			args[i] = render(arg)
		}
		return render(node.Fun) + "(" + strings.Join(args, ", ") + ")"
	case *ast.KeyValueExpr:
		return render(node.Key) + ": " + render(node.Value)
	case *ast.BasicLit:
		return node.Value
	}
	return "?"
}

// wiredCalls is every call and keyed field of the production files of this
// package, as source text.
func wiredCalls(t *testing.T) []string {
	t.Helper()
	var wired []string
	for path, file := range productionFiles(t) {
		if !strings.HasPrefix(path, "../../cmd/server/") {
			continue
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.CallExpr:
				wired = append(wired, render(node))
			case *ast.KeyValueExpr:
				wired = append(wired, render(node))
			case *ast.AssignStmt:
				if len(node.Lhs) == 1 && len(node.Rhs) == 1 {
					wired = append(wired, render(node.Lhs[0])+" = "+render(node.Rhs[0]))
				}
			}
			return true
		})
	}
	return wired
}

// EXC-914: the locks and leaders that make two replicas safe are plain calls in
// the wiring. Removing one leaves every unit test green and the second replica
// running the step twice, so each is pinned here, as written.
func TestTheReplicaSafeguardsAreWired(t *testing.T) {
	wired := wiredCalls(t)
	for name, want := range map[string]string{
		"secrets lock and storage budget":         "shareReplicaLocks(sqlStore, storageBudget)",
		"host MySQL run lock":                     "shareHostMySQLRunLock(hostMySQLBackups, sqlStore)",
		"host MySQL backup sweep leader":          "startHostMySQLBackups(hostMySQLBackups, store, leaderLock(sqlStore, hostMySQLBackupLockID))",
		"host Postgres WAL sweep leader":          "leaderLock(sqlStore, hostPostgresWALLockID))",
		"host MySQL binlog sweep leader":          "leaderLock(sqlStore, mysqlBinlogShipLockID)",
		"host log shipper leader":                 "Leader: service.NewLeadership(leaderLock(d.sqlStore, hostLogsLockID))",
		"Kubernetes backup naming":                "k8sAdapter.SetNameLock(nameLock)",
		"MySQL backup naming":                     "adapter.SetNameLock(nameLock)",
		"name lock comes from inner pool":         "innerLockOf(sqlStore)",
		"app publish lock across replicas":        "locks: innerLockOf(sqlStore)",
		"connection budget at boot":               "checkConnectionBudget(context.Background(), pgStore.DB(), cfg.PlatformDBMaxConns, cfg.ProvisioningReplicas)",
		"preview sweep leader":                    "startPreviewSweep(context.Background(), sitesSvc, service.NewLeadership(leaderLock(sqlStore, previewSweepLockID)))",
		"app preview sweep runs":                  "runAppPreviewSweep(context.Background(), previews, args.previews.leadership, appPreviewSweepInterval)",
		"app preview waits for its deploy":        "support.Deploys = args.deploys",
		"app preview sweep leader":                "leadership: service.NewLeadership(leaderLock(sqlStore, appPreviewSweepLockID))",
		"app preview standing":                    "standing: apppreviews.NewProjectStanding(newOrgGuard(store, sqlStore), store, containerFinderOf(sqlStore))",
		"custom-domain sweep leader":              "startHostnameSweep(context.Background(), sitesSvc, service.NewLeadership(leaderLock(sqlStore, hostnameSweepLockID)))",
		"function deploy turn across replicas":    "fnHandler.UseTurnStore(edgefn.NewPostgresTurnStore(pg.DB()))",
		"function calls wake the due-work table":  "fnHandler.SetDueNotifier(dueNotifierOf(sqlStore))",
		"backup schedules keep their due rows":    "Due: dueWorkStoreOf(sqlStore)",
		"legacy function sweep yields to cutover": "Enabled: legacyFunctionSweepRuns(cfg)",
		"legacy backup cron yields to cutover":    "legacyBackupCronRuns(cfg)",
		"dispatcher runs function tasks":          "storage.DueFunctionTasks: duework.NewTaskHandler(functionHandlers)",
		"dispatcher runs function cron":           "storage.DueFunctionCron: duework.NewCronHandler(functionHandlers)",
		"dispatcher runs backups":                 "storage.DueBackup: duework.NewBackupHandler(",
		"dispatcher is started on cutover":        "startDueWork(cfg, sqlStore, store, fnHandler, projectDB, deps.backupHandler)",
		"MCP confirmation tokens":                 "mcpConfirms: mcpConfirmStoreOf(sqlStore)",
		"suspensions read for project requests":   "orgGuard: newOrgGuard(store, sqlStore).WithReplicas(cfg.ProvisioningReplicas)",
		"suspensions read for functions":          "fnHandler.SetOrgGuard(newOrgGuard(store, sqlStore).WithReplicas(cfg.ProvisioningReplicas))",
		"suspensions read for sites":              "OrgGuard: newOrgGuard(sqlStore, sqlStore).WithReplicas(cfg.ProvisioningReplicas)",
		"one table import per project":            "imports.SetProjectLock(lifecycleLockOf(sqlStore))",
		"connections of stopped projects dropped": "startStoppedProjectSweep(cfg, store, projectDB, deps.schemaHandler)",
		"function call limit shared out":          "fnHandler.SetRateLimit(callShare, float64(callShare))",
		"stop ends inside the grace period":       "endWithin(backgroundStopLimit, os.Exit, releaseDeployClaims(deploys))",
		"MCP settings get the tokens":             "settings.Confirmations = d.mcpConfirms",
	} {
		found := false
		for _, call := range wired {
			if strings.Contains(call, want) || strings.HasPrefix(call, want) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%s is not wired: no %q in cmd/server", name, want)
		}
	}
}
