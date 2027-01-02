package handler

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"unicode"
)

// The error boundary lint (EXC-1070 slice B). A customer reads what writePublicError lets through, so:
//
//  1. a server failure (500, 502) is never answered with safeError's scrubbed text, and an error
//     local to the handler never has its Error() text written at 500 or 502: zero tolerance;
//  2. an error local to the handler never has its Error() text written at any other status in a NEW
//     place: the places that do today are counted per file in ownErrorTextBaseline (slice C of the
//     sweep takes them one by one). The count may only go down: a lower count fails until the
//     baseline is lowered with it, so a fixed site cannot be quietly replaced by a new one.
//
// Staff files (admin*.go) answer the platform operator behind a platform role (routepolicy), who needs
// the detail an error holds; they are the only exemption.

// ownErrorTextBaseline is how many `x.Error()` texts each file writes at a status below 500 today.
var ownErrorTextBaseline = map[string]int{
	"account_delete.go":              5,
	"account_transfer.go":            3,
	"app_canary.go":                  1,
	"app_deploy.go":                  3,
	"app_deploy_refusals.go":         5,
	"app_domains.go":                 2,
	"app.go":                         6,
	"app_logs.go":                    1,
	"app_proxy_guard.go":             2,
	"app_secret.go":                  3,
	"apps_git.go":                    3,
	"app_switch_back.go":             2,
	"app_templates.go":               4,
	"auth.go":                        1,
	"auth_tokens.go":                 2,
	"backfill.go":                    3,
	"backup_copy.go":                 3,
	"backup.go":                      8,
	"cancel_deletion.go":             1,
	"credits_bulk.go":                2,
	"credits.go":                     2,
	"db_endpoint_bans.go":            3,
	"db_source_allowlist.go":         2,
	"documentdb_collections.go":      4,
	"documentdb_users.go":            1,
	"email_tokens.go":                3,
	"function_egress.go":             1,
	"function_scheduler_internal.go": 1,
	"helpers.go":                     4,
	"host_monitoring.go":             1,
	"iam_policies.go":                2,
	"internal_email.go":              2,
	"log_drains.go":                  3,
	"major_upgrade.go":               2,
	"metrics_keys.go":                1,
	"migration.go":                   2,
	"notice.go":                      2,
	"permissions.go":                 9,
	"project_auth_guest.go":          1,
	"project_auth_hooks.go":          2,
	"project_auth_mfa.go":            3,
	"project_auth_providers.go":      2,
	"provision_decode.go":            2,
	"provisioning.go":                4,
	"query_activity.go":              3,
	"read_replicas.go":               3,
	"read_replicas_promotion.go":     1,
	"registry_credential.go":         1,
	"request_metrics.go":             1,
	"retained_backups_actions.go":    2,
	"retry_failed.go":                2,
	"schema_apidiff.go":              1,
	"schema_data.go":                 1,
	"schema.go":                      1,
	"shared_variables.go":            1,
	"signup_guard.go":                2,
	"sites_git.go":                   5,
	"sites.go":                       6,
	"sites_previews.go":              1,
	"snapshot.go":                    1,
	"ssh_keys_add.go":                2,
	"storage.go":                     4,
	"storage_s3_keys.go":             3,
	"studio_email_change.go":         2,
	"tier_config.go":                 1,
	"trust_verify.go":                3,
}

func isStaffFile(path string) bool {
	return strings.HasPrefix(filepath.Base(path), "admin")
}

// isResponseWriter is the calls that put a message in a response.
func isResponseWriter(call *ast.CallExpr) bool {
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		return fn.Name == "httpError"
	case *ast.SelectorExpr:
		pkg, ok := fn.X.(*ast.Ident)
		return ok && pkg.Name == "http" && fn.Sel.Name == "Error"
	}
	return false
}

// isSentinelName says whether a name is an error variable defined once and vetted at its definition.
func isSentinelName(name string) bool {
	if strings.HasPrefix(name, "Err") {
		return true
	}
	runes := []rune(name)
	return strings.HasPrefix(name, "err") && len(runes) > 3 && unicode.IsUpper(runes[3])
}

// localErrorTexts finds `x.Error()` where x is an error local to the handler (a variable, a call result,
// a typed error): its text may wrap anything. A sentinel's own sentence is not one.
func localErrorTexts(expr ast.Expr) []ast.Node {
	var found []ast.Node
	ast.Inspect(expr, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 0 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Error" {
			return true
		}
		switch recv := sel.X.(type) {
		case *ast.Ident:
			if isSentinelName(recv.Name) {
				return true
			}
		case *ast.SelectorExpr:
			if isSentinelName(recv.Sel.Name) {
				return true
			}
		}
		found = append(found, call)
		return true
	})
	return found
}

// isServerFailureStatus reads a status expression: 500 or 502 written as a constant, a number, the words this package
// has for a failure outside of it (outsideFailed, statusMayBeDone), or the
// fallback of a helper that computes it (unsettledOr(err, http.StatusInternalServerError)).
func isServerFailureStatus(expr ast.Expr) bool {
	failure := false
	ast.Inspect(expr, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.SelectorExpr:
			if v.Sel.Name == "StatusInternalServerError" || v.Sel.Name == "StatusBadGateway" {
				failure = true
			}
		case *ast.Ident:
			failure = failure || v.Name == "outsideFailed" || v.Name == "statusMayBeDone"
		case *ast.BasicLit:
			if v.Value == "500" || v.Value == "502" {
				failure = true
			}
		}
		return true
	})
	return failure
}

func usesSafeError(expr ast.Expr) bool {
	scrubbed := false
	ast.Inspect(expr, func(n ast.Node) bool {
		if inner, ok := n.(*ast.CallExpr); ok {
			if name, ok := inner.Fun.(*ast.Ident); ok && (name.Name == "safeError" || name.Name == "safeErrorIn") {
				scrubbed = true
			}
		}
		return true
	})
	return scrubbed
}

type finding struct {
	pos       string
	zeroRule  bool
	ownErrors int
}

// scanSource reads one file's source: the places that answer a customer with text no one vetted.
func scanSource(path string, src any) ([]finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		return nil, err
	}
	var found []finding
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || !isResponseWriter(call) || len(call.Args) < 3 {
			return true
		}
		serverFailure := isServerFailureStatus(call.Args[2])
		if serverFailure && usesSafeError(call.Args[1]) {
			found = append(found, finding{pos: fset.Position(call.Pos()).String(), zeroRule: true})
		}
		for _, bad := range localErrorTexts(call.Args[1]) {
			found = append(found, finding{pos: fset.Position(bad.Pos()).String(), zeroRule: serverFailure, ownErrors: 1})
		}
		return true
	})
	return found, nil
}

func customerFiles(t *testing.T) []string {
	t.Helper()
	var files []string
	for _, root := range []string{".", "../buildegress"} {
		err := filepath.Walk(root, func(path string, info os.FileInfo, walkErr error) error {
			if walkErr != nil || info.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || isStaffFile(path) {
				return walkErr
			}
			files = append(files, path)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	sort.Strings(files)
	return files
}

// scanCustomerFiles reads every customer-facing handler file: the zero-tolerance places, and the count of
// error texts written below 500 per file.
func scanCustomerFiles(t *testing.T) ([]string, map[string]int) {
	t.Helper()
	var violations []string
	counts := map[string]int{}
	for _, path := range customerFiles(t) {
		found, err := scanSource(path, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range found {
			if f.zeroRule {
				violations = append(violations, f.pos+": a server failure answered with an error's own or scrubbed text; use writePublicError")
				continue
			}
			counts[filepath.Base(path)] += f.ownErrors
		}
	}
	return violations, counts
}

func TestNoServerFailureIsAnsweredWithAnErrorsOwnText(t *testing.T) {
	violations, counts := scanCustomerFiles(t)
	if len(violations) > 0 {
		t.Fatalf("%d places answer a customer with text no one vetted (EXC-1070):\n%s", len(violations), strings.Join(violations, "\n"))
	}
	for name, count := range counts {
		if count > ownErrorTextBaseline[name] {
			t.Errorf("%s writes %d error texts below 500, %d allowed: answer through writePublicError or a sentinel's own sentence", name, count, ownErrorTextBaseline[name])
		}
	}
	for name, allowed := range ownErrorTextBaseline {
		if counts[name] < allowed {
			t.Errorf("%s writes %d error texts below 500, the baseline says %d: lower ownErrorTextBaseline[%q] to %d", name, counts[name], allowed, name, counts[name])
		}
	}
}

// The scan has to see what it claims to see: break it on purpose and it must report.
func TestTheErrorTextScanReportsWhatItClaimsTo(t *testing.T) {
	src := `package x
func a(w W, err error) { httpError(w, err.Error(), 400) }
func b(w W, err error) { httpError(w, "x: "+err.Error(), 409) }
func c(w W) { httpError(w, ErrThing.Error(), 400); httpError(w, pkg.ErrThing.Error(), 400); httpError(w, errThing.Error(), 400) }
func f(w W) { httpError(w, "fixed sentence", 400) }
func d(w W, err error) { httpError(w, safeError(err), http.StatusInternalServerError) }
func e(w W, err error) { httpError(w, safeError(err), http.StatusBadRequest) }
func g(w W, err error) { httpError(w, safeError(err), 502) }
func h(w W, err error) { httpError(w, safeError(err), unsettledOr(err, http.StatusInternalServerError)) }
func i(w W, err error) { httpError(w, err.Error(), http.StatusBadGateway) }
func j(w W, err error) { http.Error(w, err.Error(), http.StatusInternalServerError) }
func k(w W, err error) { httpError(w, safeError(err), outsideFailed(w)) }
func l(w W, err error) { httpError(w, err.Error(), statusMayBeDone) }`
	found, err := scanSource("x.go", src)
	if err != nil {
		t.Fatal(err)
	}
	var zero, own int
	for _, f := range found {
		if f.zeroRule {
			zero++
		}
		own += f.ownErrors
	}
	// zero rule: d, g, h (safeError at 500/502), i, j (own text at 500/502), k, l (outside). Own text anywhere: a, b, i, j, l.
	if zero != 7 || own != 5 {
		t.Fatalf("the scan found %d zero-tolerance places and %d own texts; want 7 and 5: %v", zero, own, found)
	}
}
