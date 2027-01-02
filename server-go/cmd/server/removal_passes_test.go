package main

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/service"
)

// ledPasses are the passes one server leads over all others, by the lock they lead with. Each goes by our rows, so one that removes
// something of a customer asks first whether those may be older than what stands outside (service.RemovalGate).
var ledPasses = map[string]struct {
	asks string // the file and the function that asks
	why  string // or why it need not
}{
	"appPreviewSweepLockID":        {asks: "app_builds.go runAppPreviewSweep"},
	"appRegistrySweepLockID":       {asks: "../../internal/service/app_registry_sweep.go Sweep"},
	"containerParityLockID":        {asks: "../../internal/service/container_parity.go sweep"},
	"deletionSweepLockID":          {asks: "../../internal/service/deletion_sweeper.go tick"},
	"majorUpgradeLockID":           {asks: "../../internal/service/major_upgrade_run.go RecoverInterrupted"},
	"previewSweepLockID":           {asks: "sites.go startPreviewSweep"},
	"restoreSweepLockID":           {asks: "../../internal/service/restore_abandoned_settle.go SettleAbandonedRestore"},
	"rollbackRetryLockID":          {asks: "../../internal/service/provisioning_rollback_retry.go RetryFailedRollbacks"},
	"storageReapLockID":            {asks: "../../internal/service/storage_reaper.go RunOnce"},
	"appDomainSweepLockID":         {why: "detaches a domain by what its DNS says now"},
	"appImageWatchLockID":          {why: "deploys newer images"},
	"appRolloutSweepLockID":        {why: "finishes rollouts, and stops copies by the time the cluster holds"},
	"autoBanLockID":                {why: "bans addresses"},
	"backupCredentialRenewLockID":  {why: "renews credentials"},
	"backupOverdueLockID":          {why: "raises alerts"},
	"backupRecordSyncLockID":       {why: "writes our rows from what the cluster holds"},
	"backupSchedulerLockID":        {why: "makes backups"},
	"banSweepLockID":               {why: "lifts bans that ended"},
	"behaviourWatchdogLockID":      {why: "raises alerts"},
	"codeLoadReconcileLockID":      {why: "writes settings of running databases"},
	"copiesReconcileLockID":        {why: "writes settings and copies of running databases"},
	"crashGuardLockID":             {why: "stops what restarts all the time, by what the cluster says now; its data stays"},
	"creditMeterLockID":            {why: "meters usage"},
	"creditNoticeLockID":           {why: "sends notices"},
	"creditZeroLockID":             {why: "stops services; their data stays"},
	"creditsSweepLockID":           {why: "settles credits in our own rows"},
	"diskGuardLockID":              {why: "sets a full database read-only"},
	"documentDBGatewayWatchLockID": {why: "starts a gateway again"},
	"documentRecordSyncLockID":     {why: "writes our record of an engine from what runs"},
	"emailRetentionLockID":         {asks: "email_retention.go sweepAccounts"},
	"freeLimitsSweepLockID":        {why: "writes limits of running apps"},
	"functionCronLockID":           {why: "calls functions"},
	"hostLogsLockID":               {why: "ships logs"},
	"hostMySQLBackupLockID":        {why: "makes backups"},
	"hostPostgresWALLockID":        {why: "ships logs of databases"},
	"hostnameSweepLockID":          {asks: "sites.go startHostnameSweep"},
	"idlePauseLockID":              {why: "pauses projects; their data stays"},
	"importReapLockID":             {why: "marks runs whose server stopped"},
	"logPlanSweepLockID":           {why: "labels namespaces"},
	"maintenanceUpdateLockID":      {why: "updates images inside the customer's window"},
	"metricsSampleLockID":          {why: "samples, and drops its own old samples"},
	"migrationReapLockID":          {why: "marks runs whose server stopped"},
	"mysqlBackupScheduleLockID":    {why: "writes backup schedules"},
	"mysqlBackupWaitLockID":        {why: "writes backup settings"},
	"mysqlBinlogShipLockID":        {why: "ships logs of databases"},
	"mysqlDiskGuardLockID":         {why: "sets a full database read-only"},
	"mysqlStatementBudgetLockID":   {why: "writes settings of running databases"},
	"mysqlTLSLockID":               {why: "renews certificates"},
	"planChangeLockID":             {why: "changes sizes"},
	"platformRoleReconcileLockID":  {why: "writes roles of running databases"},
	"poolAlertSweepLockID":         {why: "raises alerts"},
	"queueWatchLockID":             {why: "raises alerts, and ends jobs that were taken back"},
	"rateLimitSweepLockID":         {why: "drops its own counters that ended"},
	"roleCertRenewLockID":          {why: "renews certificates"},
	"serverSitesSweepLockID":       {why: "routes sites or takes them off the route; they stay"},
	"warmPoolLockID":               {why: "puts databases to sleep and wakes them"},
	"watcherImageLockID":           {why: "updates the image of a watcher"},
}

// A new pass needs a lock of its own, so it cannot come without a line above. What every server runs for itself is not seen here.
func TestEveryLedPassAsksTheGateOrSaysWhyNot(t *testing.T) {
	locks := lockNames(t)
	if len(locks) < 50 {
		t.Errorf("only %d locks found", len(locks))
	}
	for _, lock := range locks {
		pass, listed := ledPasses[lock]
		if !listed || (pass.asks == "") == (pass.why == "") {
			t.Errorf("%s: say in ledPasses where this pass asks whether our database is older, or why it need not", lock)
			continue
		}
		if file, function, _ := strings.Cut(pass.asks, " "); pass.asks != "" && !asksTheGate(t, file, function) {
			t.Errorf("%s: %s in %s does not ask whether our database is older", lock, function, file)
		}
	}
	for lock := range ledPasses {
		if !slices.Contains(locks, lock) {
			t.Errorf("%s is no lock any more", lock)
		}
	}
}

// lockNames are the constants of this package that end in LockID.
func lockNames(t *testing.T) (names []string) {
	t.Helper()
	files, _ := filepath.Glob("*.go")
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		ast.Inspect(parsed(t, file), func(n ast.Node) bool {
			if spec, ok := n.(*ast.ValueSpec); ok {
				for _, name := range spec.Names {
					if strings.HasSuffix(name.Name, "LockID") {
						names = append(names, name.Name)
					}
				}
			}
			return true
		})
	}
	return names
}

func asksTheGate(t *testing.T, file, function string) (asks bool) {
	t.Helper()
	for _, decl := range parsed(t, file).Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == function {
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				asks = asks || ok && slices.Contains([]string{"mayRemove", "unlessOlder", "refuse"}, calledName(call))
				return true
			})
		}
	}
	return asks
}

// calledName is the name of the function or method that is called; one that is only mentioned asks nothing.
func calledName(call *ast.CallExpr) string {
	switch called := call.Fun.(type) {
	case *ast.Ident:
		return called.Name
	case *ast.SelectorExpr:
		return called.Sel.Name
	}
	return ""
}

func parsed(t *testing.T, file string) *ast.File {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestAPassWaitsWhileTheDatabaseIsOlder(t *testing.T) {
	passes := 0
	pass := func(context.Context) { passes++ }
	unlessOlder(func(context.Context) error { return service.ErrPlatformDatabaseOlder }, pass)(t.Context())
	if passes != 0 {
		t.Error("it ran all the same")
	}
	unlessOlder(mayRemoveNow, pass)(t.Context())
	if passes != 1 {
		t.Errorf("all well, and it ran %d times", passes)
	}
}
