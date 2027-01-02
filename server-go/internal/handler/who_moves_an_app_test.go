package handler

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// moves are the calls that stop, start, pause, open or close what an account serves.
var moves = map[string]bool{
	"PauseApp": true, "PauseAppInBackground": true, "ResumeApp": true, "ResumeAppInBackground": true, "StopApp": true, "KeepAppPaused": true,
	"LeaveAppsToTheirOwner": true, "LeaveStoppedForOwner": true, "KeepStopped": true, "RecordStoppedByDeletion": true, // they only change a mark
	"PauseAppForCredit": true, "SuspendForCrashLoop": true, "StopAppLoadingCode": true, "DeployAppAs": true,
	"StopProjectWorkloads": true, "SuspendProjectWorkloads": true, "RestartFunctionRuntime": true, "WithdrawProjectWorkloads": true,
	"PauseAppWorkload": true, "ResumeAppWorkload": true, "SuspendAppWorkload": true,
	"RouteProjectSites": true, "UnrouteProjectSites": true,
	"StopByOwner": true, "StopBySuspension": true, "StopByCrashGuard": true, "StopByCodeCheck": true, "StopByCredit": true, "StopByDeletion": true,
}

// portMoves are too common as names: they count in the service package, with a project as their argument.
var portMoves = map[string]bool{"Publish": true, "Withdraw": true}

// moversOf names "function move" for every mention in one file, a method taken as a value too.
func moversOf(file *ast.File) []string {
	found := map[string]bool{}
	for _, decl := range file.Decls {
		where := "a variable"
		if fn, ok := decl.(*ast.FuncDecl); ok {
			where = fn.Name.Name
		}
		ast.Inspect(decl, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.InterfaceType:
				return false
			case *ast.SelectorExpr:
				if moves[n.Sel.Name] {
					found[where+" "+n.Sel.Name] = true
				}
			case *ast.CallExpr:
				if fn, ok := n.Fun.(*ast.SelectorExpr); ok && portMoves[fn.Sel.Name] && file.Name.Name == "service" && len(n.Args) == 2 {
					found[where+" "+fn.Sel.Name] = true
				}
			}
			return true
		})
	}
	return slices.Sorted(maps.Keys(found))
}

// movers is everybody who stops, starts, pauses, opens or closes an app, a site, a function or a port, and what a
// suspension and its release make of it.
var movers = map[string]string{
	"cmd/server/wire_credits_zero.go pause PauseAppForCredit":                              "credit: stopped for it stays, credit starts it",
	"cmd/server/wire_credits_zero.go resume ResumeApp":                                     "credit: stopped for it stays, credit starts it",
	"internal/adminconsole/suspension_limit.go stopApp StopApp":                            "the suspension and its release",
	"internal/adminconsole/suspension_release.go resume ResumeApp":                         "the suspension and its release",
	"internal/adminconsole/suspension_release.go resume StopApp":                           "the suspension and its release",
	"internal/adminconsole/suspension_release.go stopOwed StopApp":                         "the suspension and its release",
	"internal/handler/app_deploy.go Pause KeepAppPaused":                                   "its owner: a pause stays, a start ends nothing",
	"internal/handler/app_deploy.go Pause PauseApp":                                        "its owner: a pause stays, a start ends nothing",
	"internal/handler/app_deploy.go Pause PauseAppInBackground":                            "its owner: a pause stays, a start ends nothing",
	"internal/handler/app_deploy.go Resume ResumeApp":                                      "its owner: a pause stays, a start ends nothing",
	"internal/handler/app_deploy.go Resume ResumeAppInBackground":                          "its owner: a pause stays, a start ends nothing",
	"internal/k8s/deno_runtime.go restartAndReconcile RestartFunctionRuntime":              "a restart of functions that run",
	"internal/service/app_build_queue.go PublishBuild Publish":                             "a message, no port",
	"internal/service/app_code_load_stop.go StopAppLoadingCode StopByCodeCheck":            "the check for outside code: stays stopped",
	"internal/service/app_crash_suspend.go SuspendForCrashLoop StopByCrashGuard":           "the crash guard: the release starts it again",
	"internal/service/app_crash_suspend.go markSuspended SuspendAppWorkload":               "the crash guard: the release starts it again",
	"internal/service/app_deletion_stop.go KeepAppPaused KeepStopped":                      "its owner's answer after an undone deletion: a pause stays",
	"internal/service/app_deletion_stop.go LeaveAppsToTheirOwner LeaveStoppedForOwner":     "a scheduled deletion: left to its owner, no release starts it",
	"internal/service/app_deletion_stop.go MarkAppsForDeletion RecordStoppedByDeletion":    "a deletion: notes which apps ran, stops none",
	"internal/service/app_deletion_stop.go dropDeletionMark RecordStoppedByDeletion":       "who starts, deploys or stops the app after it: the mark ends, the stop's name counts",
	"internal/service/app_deletion_stop.go startAgain ResumeApp":                           "a deletion: the project's status refuses, given up it is started",
	"internal/service/app_deletion_stop.go startAgain StopByDeletion":                      "a deletion: the project's status refuses, given up it is started",
	"internal/service/app_deploy.go DeployApp DeployAppAs":                                 "its owner deploys: running is what the release wants",
	"internal/service/app_deploy_image.go DeployCurrent DeployAppAs":                       "its owner deploys: running is what the release wants",
	"internal/service/app_disk.go stopForDisk PauseAppWorkload":                            "a disk change of an app that is stopped or being started",
	"internal/service/app_lifecycle.go PauseApp StopByOwner":                               "the one place that stops and the one that starts",
	"internal/service/app_lifecycle.go PauseAppForCredit StopByCredit":                     "the one place that stops and the one that starts",
	"internal/service/app_lifecycle.go ResumeApp ResumeAppWorkload":                        "the one place that stops and the one that starts",
	"internal/service/app_lifecycle.go StopApp StopBySuspension":                           "the one place that stops and the one that starts",
	"internal/service/app_lifecycle.go stopHeld PauseAppWorkload":                          "the one place that stops and the one that starts",
	"internal/service/app_lifecycle.go pause StopByOwner":                                  "the one place that stops and the one that starts",
	"internal/service/app_lifecycle_background.go PauseAppInBackground PauseApp":           "its owner's click, in the background",
	"internal/service/app_lifecycle_background.go ResumeAppInBackground ResumeApp":         "its owner's click, in the background",
	"internal/service/app_project_stop.go RestartFunctionRuntime RestartFunctionRuntime":   "named by its caller: suspension or deletion",
	"internal/service/app_project_stop.go StopProjectWorkloads StopByDeletion":             "named by its caller: suspension or deletion",
	"internal/service/app_project_stop.go SuspendProjectWorkloads StopBySuspension":        "named by its caller: suspension or deletion",
	"internal/service/app_project_stop.go stopServing WithdrawProjectWorkloads":            "named by its caller: suspension or deletion",
	"internal/service/code_load_reconcile.go stop StopAppLoadingCode":                      "the check for outside code: stays stopped",
	"internal/service/crash_guard.go sweepApp SuspendForCrashLoop":                         "the crash guard: the release starts it again",
	"internal/service/db_endpoint_standing.go publishUnlessSuspended Publish":              "a resume or a staff move: brings back the port of a running database, as the release does",
	"internal/service/db_endpoint_standing.go publishUnlessSuspended Withdraw":             "a resume or a staff move while suspended: stays closed, the release opens it, or the resume of a paused one",
	"internal/service/db_read_address.go Publish Publish":                                  "passes on what the port does",
	"internal/service/db_read_address.go Withdraw Withdraw":                                "passes on what the port does",
	"internal/service/deletion_goes_on.go leaveStoppedApps LeaveAppsToTheirOwner":          "a scheduled deletion: left to its owner, no release starts it",
	"internal/service/deletion_goes_on.go restoreServing RestartFunctionRuntime":           "a deletion: the project's status refuses, given up it is started",
	"internal/service/deletion_goes_on.go restoreServing RouteProjectSites":                "a deletion: the project's status refuses, given up it is started",
	"internal/service/deletion_grace.go cancelDeletion RestartFunctionRuntime":             "a deletion: the project's status refuses, given up it is started",
	"internal/service/deletion_grace.go routeSites RouteProjectSites":                      "a deletion: the project's status refuses, given up it is started",
	"internal/service/deletion_grace.go stopWhatOpenedBeforeTheGrace StopProjectWorkloads": "a deletion: the project's status refuses, given up it is started",
	"internal/service/deletion_grace.go stopWorkloads StopProjectWorkloads":                "a deletion: the project's status refuses, given up it is started",
	"internal/service/deletion_grace.go stopWorkloads UnrouteProjectSites":                 "a deletion: the project's status refuses, given up it is started",
	"internal/service/deletion_grace.go takeBackFailedCancel StopProjectWorkloads":         "a deletion: the project's status refuses, given up it is started",
	"internal/service/deletion_grace.go takeBackFailedCancel UnrouteProjectSites":          "a deletion: the project's status refuses, given up it is started",
	"internal/service/pause.go stopServing Withdraw":                                       "the database's pause: the release says later (ErrProjectNotYet) or leaves a paused one",
	"internal/service/policy_change_publisher.go PublishConfirmed Publish":                 "a message, no port",
	"internal/service/policy_change_publisher.go PublishPolicyChange Publish":              "a message, no port",
	"internal/service/policy_change_publisher.go PublishSigningKeysChanged Publish":        "a message, no port",
	"internal/service/work_bell.go RingWork Publish":                                       "a message, no port",
	"internal/service/suspension_serving.go Restore Publish":                               "the suspension and its release",
	"internal/service/suspension_serving.go Restore RestartFunctionRuntime":                "the suspension and its release",
	"internal/service/suspension_serving.go Restore RouteProjectSites":                     "the suspension and its release",
	"internal/service/suspension_serving.go Stop SuspendProjectWorkloads":                  "the suspension and its release",
	"internal/service/suspension_serving.go Stop UnrouteProjectSites":                      "the suspension and its release",
	"internal/service/suspension_serving.go Stop Withdraw":                                 "the suspension and its release",
	"internal/storage/postgres/pg_credit_stopper.go RecordStopped StopByCredit":            "credit: only reads the name, stops none",
	"internal/storage/postgres/pg_credit_stopper.go a variable StopByCredit":               "credit: only reads the name, stops none",
}

func TestEverybodyWhoStopsOrStartsIsOnTheList(t *testing.T) {
	seen := map[string]bool{}
	err := filepath.WalkDir("../..", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.Contains(path, "/testutil/") {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		for _, mover := range moversOf(file) {
			name := strings.TrimPrefix(path, "../../") + " " + mover
			seen[name] = true
			if movers[name] == "" {
				t.Errorf("%s is new: what does the release of a suspended account do with it? Give the stop its own apphost.StoppedBy and add it here", name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for name := range movers {
		if !seen[name] {
			t.Errorf("%s is on the list and not in the code", name)
		}
	}
}

func TestTheListOfMoversKnowsEverySpelling(t *testing.T) {
	for body, want := range map[string]int{
		"s.PauseApp(ctx, p, a)":                             1,
		"stop := s.PauseApp; stop(ctx, p, a)":               1,
		"run(s.apps.ResumeApp)":                             1,
		"(*T).StopApp(s, ctx, p, a)":                        1,
		"s.pause(ctx, p, a, apphost.StopByCredit, f, nil)":  1,
		"s.endpoints.Publish(ctx, inst)":                    1,
		"go func() { _ = r.UnrouteProjectSites(ctx, p) }()": 1,
		"log.Print(\"PauseApp\")":                           0,
	} {
		file, err := parser.ParseFile(token.NewFileSet(), "x.go", "package service\nfunc f() { "+body+" }", 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := moversOf(file); len(got) != want {
			t.Errorf("%s: %v", body, got)
		}
	}
}
