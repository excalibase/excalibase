package main

import (
	"go/ast"
	"os"
	"path/filepath"
	"regexp"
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
		"connection budget at boot":               "checkConnectionBudget(context.Background(), pgStore.DB(), cfg.PlatformDBMaxConns, cfg.ProvisioningReplicas, listenerConnections(cfg))",
		"preview sweep leader":                    "startPreviewSweep(context.Background(), sitesSvc, service.NewLeadership(leaderLock(sqlStore, previewSweepLockID)), provSvc.RefuseRemoving)",
		"app preview sweep runs":                  "runAppPreviewSweep(context.Background(), previews, args.previews.leadership, appPreviewSweepInterval, args.previews.refuseRemoving)",
		"app preview sweep asks first":            "refuseRemoving: provSvc.RefuseRemoving",
		"app preview waits for its deploy":        "support.Deploys = args.deploys",
		"app preview sweep leader":                "leadership: service.NewLeadership(leaderLock(sqlStore, appPreviewSweepLockID))",
		"app preview standing":                    "standing: apppreviews.NewProjectStanding(newOrgGuard(cfg.ProvisioningReplicas, store, sqlStore), store, containerFinderOf(sqlStore))",
		"custom-domain sweep leader":              "startHostnameSweep(context.Background(), sitesSvc, service.NewLeadership(leaderLock(sqlStore, hostnameSweepLockID)), provSvc.RefuseRemoving)",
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
		"one table import per project":            "imports.SetProjectLock(importLockOf(cfg.ProvisioningReplicas, sqlStore))",
		"connections of stopped projects dropped": "startStoppedProjectSweep(cfg, replicas.many, store, projectDB, deps.schemaHandler)",
		"live replicas are counted":               "startReplicaWatch(cfg.ProvisioningReplicas, sqlStore)",
		"function call limit shared out":          "fnHandler.SetRateLimit(callShare, float64(callShare))",
		"stop ends inside the grace period":       "boundedRelease(cfg.ProvisioningReplicas, backgroundStopLimit, os.Exit, releaseTogether(releaseDeployClaims(deps.appDeploySvc), waitForMigrationRuns(deps.migrationSvc), waitForImportRuns(deps.tableImportHandler)))",
		"interrupted imports are settled":         "startImportReaper(sqlStore, deps.tableImportHandler)",
		"MCP settings get the tokens":             "settings.Confirmations = d.mcpConfirms",
		"S3 keys ask the project's standing":      "serveS3KeysByProject(cfg, keys, sqlStore)",
		"S3 keys go with a deleted project":       "provSvc.SetS3KeyPurger(keys)",
		"copies that do not fill raise an alert":  "watchFillingCopies(provSvc, alertSvc, adminAlertNotifier(cfg, sqlStore, emailSender, alertSvc))",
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

// Every suspension check is made by newOrgGuard, which needs the replica count: a guard built
// without it keeps what another pod changed (EXC-916).
func TestEverySuspensionGuardIsToldTheReplicaCount(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	guards := 0
	for _, name := range files {
		if !strings.HasSuffix(name, "_test.go") {
			guards += checkOrgGuards(t, name)
		}
	}
	if guards < 15 {
		t.Errorf("found %d guards: the search no longer matches how they are built", guards)
	}
}

var orgGuardCall = regexp.MustCompile(`newOrgGuard\(([^,)]*)`)

// checkOrgGuards fails for each guard a file builds without the configured count, and answers how many it builds.
func checkOrgGuards(t *testing.T, name string) int {
	t.Helper()
	source, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	if strings.Contains(text, "orgguard.New(") && (name != "org_guard.go" || !strings.Contains(text, ".WithReplicas(replicas)")) {
		t.Errorf("%s builds a suspension guard that is not told the replica count", name)
	}
	calls := orgGuardCall.FindAllStringSubmatch(text, -1)
	for _, call := range calls {
		if !strings.HasSuffix(call[1], "eplicas") && call[1] != "replicas int" {
			t.Errorf("%s: newOrgGuard(%s...) is not given the configured replica count", name, call[1])
		}
	}
	return len(calls)
}
