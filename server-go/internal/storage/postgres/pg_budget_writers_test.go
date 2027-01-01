package postgres

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Every function that writes a service's size or running state either goes
// through the plan budget gate or is named here with the reason it can never
// grow what an org reserves. A new writer that is in neither list fails this
// test, so a growth path cannot be added without a decision about admission.
var admittedWriters = map[string]string{
	"storage/postgres/pg_instances.go:insertInstance":            "admitted by admitInsert, in the create transaction",
	"storage/postgres/pg_budget.go:admitInsert":                  "is the gate: admits the row's reservation, then writes it",
	"storage/postgres/pg_instances_write.go:update":              "admits through admitUpdate and its admitStatusChange under the org lock while the budget is on",
	"storage/postgres/pg_instances_limit.go:writeWithinOrgLimit": "admits through admitStatusChange under the org lock",
	"storage/postgres/pg_projects.go:UpdateDatabase":             "admitted by admitStatusChange under the org lock",
	"storage/postgres/pg_instances.go:updateInstanceHeld":        "is the row write: updateInstance is admitted by update and writeWithinOrgLimit, a restore step keeps the size it holds",
	"storage/postgres/pg_restore_run.go:updateInstance":          "admitted by update and writeWithinOrgLimit",
	"storage/postgres/pg_instances.go:UpdateStorageSizeIfStatus": "admits the disk it grows",
	"storage/postgres/pg_instances_no_database.go:recordChoices": "admits the database being added",
	"storage/postgres/pg_budget.go:EnsureFunctionsRuntime":       "admits the functions runtime",
	"apphost/postgres_store.go:insert":                           "admits the new app, or the hidden app of a preview",
	"apphost/postgres_store.go:Update":                           "admits a replica, tier or disk change, through updateAppInTx",
	"apphost/postgres_store.go:updateAppInTx":                    "is the app write: admits the change's growth, then writes the record",
	"apphost/postgres_deploy_store.go:RecordSwitch":              "writes a switch back's app record through updateAppInTx, which admits it",
	"apphost/postgres_store.go:transition":                       "admits a status that starts the app again",
	"apphost/postgres_deploy_store.go:RecordResize":              "admits the size a plan change gives the app",
}

var neverGrowWriters = map[string]string{
	"storage/postgres/pg_restore_run.go:UpdateRestoreRun":                   "moves the steps of a restore whose row is RESTORING and keeps the size it holds",
	"storage/postgres/pg_instances_copies.go:UpdateCopiesIfStatus":          "records the copies a change already admitted through ReserveDatabaseSize; the reservation is held first and put back if this fails",
	"storage/postgres/pg_instances_copies.go:FillCopiesIfUnset":             "records the copies the cluster already runs on a row that had none; the reservation was recorded when the cluster was sized",
	"storage/postgres/pg_replica_promote.go:recordPromotionBackup":          "writes backup settings in the promotion's own transaction, not size",
	"storage/postgres/pg_instances.go:RecordRollbackRetry":                  "writes the rollback log and failure text",
	"storage/postgres/pg_instances.go:UpdateParametersIfStatus":             "writes Postgres parameters, not size",
	"storage/postgres/pg_instances_deletion.go:beginDeletion":               "the claim BeginDeletion and BeginDeletionIfStatus share: it moves a project towards deletion, which releases",
	"storage/postgres/pg_instances_deletion.go:RecordDeletionRequest":       "writes when and how a deletion was asked for and the backup to take before it; no size, and the status stays as it is",
	"storage/postgres/pg_instances_deletion.go:WriteDeletionProtection":     "writes the deletion protection only; no size, and the status stays as it is",
	"storage/postgres/pg_instances.go:RecordDeletionFailure":                "keeps a project in a deletion status",
	"storage/postgres/pg_instances.go:RecordRestoreInterrupted":             "writes a step and a reason",
	"storage/postgres/pg_apps_namespace_guard.go:RecordDeletionHeldBy":      "names the sibling a scheduled row waits for",
	"storage/postgres/pg_instances.go:RecordPauseAttempt":                   "counts a pause attempt",
	"storage/postgres/pg_container_database.go:markStubFilled":              "moves a stub the fill just admitted from ACTIVE to PROVISIONING, which reserves the same size",
	"storage/postgres/pg_instances_no_database.go:recordDatabaseAdded":      "flips a flag; StartDatabaseAdd already admitted and recorded the size",
	"storage/postgres/pg_instances_no_database.go:reopenFailedRow":          "a failed project holds nothing and reopens holding nothing (no database, no reservation); StartDatabaseAdd admits the database and the project slot in the same transaction",
	"storage/postgres/pg_major_upgrades.go:UpdateMajorUpgrade":              "records an upgrade run's status on a running database",
	"storage/postgres/pg_major_upgrades.go:MarkMajorUpgradeConverted":       "records the new version on a running database",
	"storage/postgres/pg_maintenance_updates.go:BackfillMaintenanceDefault": "flips auto_minor_version_upgrade only; no size or state",
	"storage/postgres/pg_instances_database_add.go:StartDatabaseAdd":        "admits the database (recordChoices) and, for a retry, the project slot (reopenForAdd) in the transaction that writes the row",
	"storage/postgres/pg_budget.go:recordReservation":                       "records the size an admission just granted",
	"storage/postgres/pg_budget.go:releaseSettledReservation":               "gives a failed add's reservation back",
	"storage/postgres/pg_budget.go:backfillOne":                             "boot backfill: records sizes already running, touches no workload",
	"storage/postgres/pg_budget.go:MarkFunctionsRuntimes":                   "boot backfill: records runtimes already running",
	"apphost/postgres_store.go:RecordLifecycleFailure":                      "writes a failure note into the record",
	"apphost/postgres_deploy_store.go:recordDeployedStatus":                 "writes the status a deploy observed, and that deploy was admitted when it started; a switch back passes the status the row already holds",
	"apphost/postgres_deploy_store.go:Finish":                               "records the status a deploy observed; the deploy was admitted when it started",
	"apphost/postgres_deploy_store.go:FinishCanary":                         "records how a canary ended; its copies were admitted when it started and at its promote",
	"apphost/postgres_suspension.go:RecordSuspension":                       "writes the suspension note; a suspension stops the app",
	"apphost/postgres_not_started.go:ClaimNotStarted":                       "notes that the owners are being told; starts nothing",
	"apphost/postgres_not_started.go:EndNotStarted":                         "notes whether the owners were told; starts nothing",
	"apphost/postgres_store.go:RecordImageWatch":                            "writes what the image watcher saw",
	"apphost/postgres_deletion_stop.go:KeepStopped":                         "ends the mark of an app that is paused; starts nothing",
	"apphost/postgres_deletion_stop.go:LeaveStoppedForOwner":                "keeps the mark of a stopped app after its deletion was scheduled; starts nothing",
	"apphost/postgres_deletion_stop.go:RecordStoppedByDeletion":             "marks an app a deletion stopped; starting it again goes through Transition, which admits it",
}

// writerCalls are the functions that hold the SQL: a function that calls one is a writer too,
// even though no statement appears in its own body.
var writerCalls = map[string]bool{"insertInstance": true, "updateInstance": true, "updateInstanceHeld": true, "updateAppInTx": true, "recordDeployedStatus": true}

var writerStatements = []string{"INSERT INTO database_instances", "UPDATE database_instances", "INSERT INTO apps", "UPDATE apps"}

// productionFiles lists the non-test Go files of the packages that write services.
func productionFiles(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, dir := range []string{".", "../../apphost"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			if !strings.HasSuffix(file, "_test.go") {
				out = append(out, file)
			}
		}
	}
	return out
}

func foundWriters(t *testing.T) map[string]bool {
	t.Helper()
	found := map[string]bool{}
	for _, file := range productionFiles(t) {
		for _, name := range writersIn(t, file) {
			found[trimPath(file)+":"+name] = true
		}
	}
	return found
}

func unlistedWriters(found map[string]bool) []string {
	var unknown []string
	for key := range found {
		if admittedWriters[key] == "" && neverGrowWriters[key] == "" {
			unknown = append(unknown, key)
		}
	}
	sort.Strings(unknown)
	return unknown
}

func TestEveryWriterOfAServiceIsAdmittedOrCannotGrowIt(t *testing.T) {
	found := foundWriters(t)
	if unknown := unlistedWriters(found); len(unknown) > 0 {
		t.Fatalf("these functions write a service's size or state with no admission decision; admit them or name why they cannot grow: %v", unknown)
	}
	for _, list := range []map[string]string{admittedWriters, neverGrowWriters} {
		for key := range list {
			if !found[key] {
				t.Errorf("%s is listed but no longer writes a service; remove it", key)
			}
		}
	}
}

func trimPath(file string) string {
	file = filepath.ToSlash(filepath.Clean(file))
	if strings.HasPrefix(file, "../../") {
		return strings.TrimPrefix(file, "../../")
	}
	return "storage/postgres/" + file
}

func writersIn(t *testing.T, file string) []string {
	t.Helper()
	source, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := parser.ParseFile(token.NewFileSet(), file, source, 0)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, declaration := range parsed.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Body == nil {
			continue
		}
		ast.Inspect(function.Body, func(node ast.Node) bool {
			if isWriterCall(node) || hasWriterStatement(node) {
				names = append(names, function.Name.Name)
				return false
			}
			return true
		})
	}
	return names
}

func isWriterCall(node ast.Node) bool {
	call, ok := node.(*ast.CallExpr)
	if !ok {
		return false
	}
	name, ok := call.Fun.(*ast.Ident)
	return ok && writerCalls[name.Name]
}

func hasWriterStatement(node ast.Node) bool {
	literal, ok := node.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return false
	}
	for _, statement := range writerStatements {
		if strings.Contains(literal.Value, statement) {
			return true
		}
	}
	return false
}

// The writers that admit must really call the gate, and so must the steps that
// grow a service without writing its row themselves.
var mustAdmit = map[string]bool{
	"storage/postgres/pg_instances.go:UpdateStorageSizeIfStatus":          true,
	"storage/postgres/pg_instances_write.go:update":                       true,
	"storage/postgres/pg_instances.go:Create":                             true,
	"storage/postgres/pg_instances_limit.go:CreateWithinOrgLimit":         true,
	"storage/postgres/pg_instances_limit.go:UpdateIfStatusWithinOrgLimit": true,
	"storage/postgres/pg_instances_limit.go:writeWithinOrgLimit":          true,
	"storage/postgres/pg_instances_no_database.go:recordChoices":          true,
	"storage/postgres/pg_container_database.go:InsertContainerDatabase":   true,
	"storage/postgres/pg_instances_no_database.go:admitAddedDatabase":     true,
	"storage/postgres/pg_budget.go:EnsureFunctionsRuntime":                true,
	"storage/postgres/pg_budget.go:ReserveDatabaseSize":                   true,
	"storage/postgres/pg_projects.go:InsertDatabase":                      true,
	"storage/postgres/pg_projects.go:UpdateDatabase":                      true,
	"apphost/postgres_store.go:insert":                                    true,
	"apphost/postgres_store.go:Update":                                    true,
	"apphost/postgres_store.go:updateAppInTx":                             true,
	"apphost/postgres_store.go:transition":                                true,
	"apphost/postgres_deploy_store.go:RecordSwitch":                       true,
	"apphost/postgres_deploy_store.go:AdmitSwitch":                        true,
	"apphost/postgres_deploy_store.go:Create":                             true,
	"apphost/postgres_deploy_store.go:RecordResize":                       true,
}

var admissionCalls = map[string]bool{"Admit": true, "AdmitNewDatabase": true, "admitApp": true, "admitInsert": true, "admitStatusChange": true, "admitDiskChange": true, "admitDeploy": true, "admitResize": true, "updateAdmitted": true, "admitAddedDatabase": true}

// admittingHelpers are shared writers that hold the gate call for their callers. A caller counts as reaching the
// gate through one only while the helper itself calls the gate, so removing it from the helper fails the helper and
// every function that relied on it.
var admittingHelpers = map[string]string{
	"updateAppInTx":       "apphost/postgres_store.go:updateAppInTx",
	"writeWithinOrgLimit": "storage/postgres/pg_instances_limit.go:writeWithinOrgLimit",
	"admitUpdate":         "storage/postgres/pg_instances_write.go:admitUpdate",
}

func TestEveryAdmittingWriterReallyCallsTheGate(t *testing.T) {
	direct, viaHelper := map[string]bool{}, map[string]bool{}
	for _, file := range productionFiles(t) {
		for name := range callersIn(t, file, isAdmissionCall) {
			direct[trimPath(file)+":"+name] = true
		}
		for name := range callersIn(t, file, callsAdmittingHelper) {
			viaHelper[trimPath(file)+":"+name] = true
		}
	}
	for key := range mustAdmit {
		if direct[key] {
			continue
		}
		if viaHelper[key] && helpersAdmit(direct) {
			continue
		}
		t.Errorf("%s no longer calls the plan budget gate, directly or through an admitting helper", key)
	}
}

// helpersAdmit is true while every admitting helper itself calls the gate.
func helpersAdmit(direct map[string]bool) bool {
	for _, key := range admittingHelpers {
		if !direct[key] {
			return false
		}
	}
	return true
}

func callsAdmittingHelper(node ast.Node) bool {
	call, ok := node.(*ast.CallExpr)
	if !ok {
		return false
	}
	switch fn := call.Fun.(type) {
	case *ast.SelectorExpr:
		return admittingHelpers[fn.Sel.Name] != ""
	case *ast.Ident:
		return admittingHelpers[fn.Name] != ""
	}
	return false
}

func isAdmissionCall(node ast.Node) bool {
	call, ok := node.(*ast.CallExpr)
	if !ok {
		return false
	}
	switch fn := call.Fun.(type) {
	case *ast.SelectorExpr:
		return admissionCalls[fn.Sel.Name]
	case *ast.Ident:
		return admissionCalls[fn.Name]
	}
	return false
}

func callersIn(t *testing.T, file string, match func(ast.Node) bool) map[string]bool {
	t.Helper()
	source, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := parser.ParseFile(token.NewFileSet(), file, source, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, declaration := range parsed.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Body == nil {
			continue
		}
		ast.Inspect(function.Body, func(node ast.Node) bool {
			if match(node) {
				out[function.Name.Name] = true
			}
			return true
		})
	}
	return out
}
