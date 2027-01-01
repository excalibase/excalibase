package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/abuse"
	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/appregistry"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
	"github.com/excalibase/provisioning-poc/internal/trust"
)

// refusingStart refuses the move to RESUMING, as the store does when the plan budget has no room for the app.
type refusingStart struct {
	*fakeAppStoreForDeploy
	refusal error
}

func (s *refusingStart) Transition(projectID, id string, from []string, to string) (*apphost.App, error) {
	if to == apphost.StatusResuming && s.refusal != nil {
		return nil, s.refusal
	}
	return s.fakeAppStoreForDeploy.Transition(projectID, id, from, to)
}

func creditUsedUp() *planbudget.Refusal {
	return &planbudget.Refusal{Dimension: "memory", CreditExhausted: true,
		Need: planbudget.Size{MemoryBytes: 1 << 30}, Budget: planbudget.Size{MemoryBytes: 1 << 30}}
}

// Start app in Studio runs in the background: what refuses it is read from the app, so it must say what the
// waiting form says. Pressed twice it says the same, and once it may start the failure is gone.
func TestAResumeRefusedForCreditIsRecordedWithWhatToDo(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusStopped)
	store := &refusingStart{fakeAppStoreForDeploy: f.apps, refusal: fmt.Errorf("record: %w", creditUsedUp())}
	f.svc.apps = store

	for press := 1; press <= 2; press++ {
		if _, err := f.svc.ResumeAppInBackground(context.Background(), f.app.ProjectID, f.app.ID, "dev"); err != nil {
			t.Fatalf("press %d: %v", press, err)
		}
		got := f.stored()
		if got.Status != apphost.StatusStopped || got.LifecycleFailure == nil {
			t.Fatalf("press %d: %+v, want still paused with the refusal", press, got)
		}
		if reason := got.LifecycleFailure.Reason; reason != creditUsedUp().Error() || !strings.Contains(reason, "add credit") {
			t.Fatalf("press %d: recorded %q, want %q", press, reason, creditUsedUp().Error())
		}
	}

	store.refusal = nil
	if _, err := f.svc.ResumeAppInBackground(context.Background(), f.app.ProjectID, f.app.ID, "dev"); err != nil {
		t.Fatal(err)
	}
	if got := f.stored(); got.Status != apphost.StatusRunning || got.LifecycleFailure != nil {
		t.Fatalf("with credit again: %+v, want running and no failure", got)
	}
}

// The process dies after the 202 and before the run has written anything: the run is taken and never made.
// The app is as it was, paused, and the button works again.
func TestAResumeThatDiesAfterThe202LeavesTheAppPausedAndCanBePressedAgain(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusStopped)
	runs := captureLifecycleRuns(f)
	before := *f.stored()

	for press := 1; press <= 2; press++ {
		if _, err := f.svc.ResumeAppInBackground(context.Background(), f.app.ProjectID, f.app.ID, "dev"); err != nil {
			t.Fatalf("press %d: %v", press, err)
		}
		if got := f.stored(); !reflect.DeepEqual(*got, before) || len(f.kube.Calls) != 0 {
			t.Fatalf("press %d, not run yet: app %+v, cluster %v; want nothing touched", press, got, f.kube.Calls)
		}
	}

	(*runs)[1]() // only the second press's run is ever made
	if got := f.stored(); got.Status != apphost.StatusRunning || got.LifecycleFailure != nil {
		t.Fatalf("pressed again: %+v, want running and no failure", got)
	}
}

// fullDisk cannot write why a start was refused.
type fullDisk struct {
	refusingStart
	full bool
}

func (s *fullDisk) RecordLifecycleFailure(projectID, id string, failure *apphost.LifecycleFailure) error {
	if s.full {
		return errors.New("could not extend file: No space left on device")
	}
	return s.fakeAppStoreForDeploy.RecordLifecycleFailure(projectID, id, failure)
}

func TestAResumeWhoseReasonCannotBeWrittenIsLoggedAndCanBePressedAgain(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusStopped)
	store := &fullDisk{refusingStart: refusingStart{fakeAppStoreForDeploy: f.apps, refusal: creditUsedUp()}, full: true}
	f.svc.apps = store
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	press := func() {
		t.Helper()
		if _, err := f.svc.ResumeAppInBackground(context.Background(), f.app.ProjectID, f.app.ID, "dev"); err != nil {
			t.Fatal(err)
		}
	}

	press()
	if got := f.stored(); got.Status != apphost.StatusStopped || got.LifecycleFailure != nil {
		t.Fatalf("with a full disk: %+v, want still paused and nothing recorded", got)
	}
	if !strings.Contains(logged.String(), "record the resume outcome: could not extend file") {
		t.Fatalf("the lost reason is not in the log: %q", logged.String())
	}

	store.full, store.refusal = false, nil
	press()
	if got := f.stored(); got.Status != apphost.StatusRunning {
		t.Fatalf("pressed again: %+v, want running", got)
	}
}

// The recorded reason is read by everybody in this project, who may not see the organisation's other projects.
func TestAStoredRefusalNamesNoProjectThatWaitsForDeletion(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusStopped)
	refusal := &planbudget.Refusal{Dimension: "disk", Need: planbudget.Size{DiskBytes: 1 << 30}, Budget: planbudget.Size{DiskBytes: 1 << 30},
		Waiting: []planbudget.Holding{{ProjectID: "proj-other", Name: "secret-shop", DiskBytes: 1 << 30}}}
	f.svc.apps = &refusingStart{fakeAppStoreForDeploy: f.apps, refusal: fmt.Errorf("record: %w", refusal)}

	if _, err := f.svc.ResumeAppInBackground(context.Background(), f.app.ProjectID, f.app.ID, "dev"); err != nil {
		t.Fatal(err)
	}
	got := f.stored().LifecycleFailure
	if got == nil || !strings.Contains(got.Reason, "a deleted project is waiting for deletion") {
		t.Fatalf("recorded %+v, want the waiting disk without its project", got)
	}
	if strings.Contains(got.Reason, "secret-shop") || strings.Contains(got.Reason, "proj-other") {
		t.Fatalf("the stored reason names another project: %q", got.Reason)
	}
}

// waitingWriters are the functions that word an app route's refusal in the waiting form.
var waitingWriters = map[string][]string{
	"../handler/app_deploy_refusals.go":  {"writeAppDeployRefusal"},
	"../handler/helpers.go":              {"writeIfPoolBusy", "writeStartRefusal", "writeOrgGuardError"},
	"../handler/plan_budget.go":          {"writePlanBudgetRefusal"},
	"../handler/storage_count_failed.go": {"writeIfCountFailed"},
}

// namedRefusals reads the errors a function tells apart: pkg.ErrName, and the types it declares for errors.As.
func namedRefusals(t *testing.T, file string, functions []string) []string {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	read := 0
	for _, decl := range parsed.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || !slices.Contains(functions, fn.Name.Name) {
			continue
		}
		read++
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			if name := refusalNamed(node); name != "" {
				names = append(names, name)
			}
			return true
		})
	}
	if read != len(functions) {
		t.Fatalf("%s: read %d of %v", file, read, functions)
	}
	return names
}

// refusalNamed is the error a piece of code names: pkg.ErrName, or *pkg.Type as errors.As declares it.
func refusalNamed(node ast.Node) string {
	switch n := node.(type) {
	case *ast.SelectorExpr:
		if pkg, ok := n.X.(*ast.Ident); ok && strings.HasPrefix(n.Sel.Name, "Err") && n.Sel.Name != "Error" {
			return pkg.Name + "." + n.Sel.Name
		}
	case *ast.StarExpr:
		if of, ok := n.X.(*ast.SelectorExpr); ok {
			return of.X.(*ast.Ident).Name + "." + of.Sel.Name
		}
	}
	return ""
}

// A refusal the waiting form words is red here until the background form has the sentence too.
func TestEveryRefusalTheWaitingFormWordsHasASentence(t *testing.T) {
	worded := map[string]error{
		"abuse.ErrProxyApp": &abuse.ProxyRefusal{}, "abuse.ErrBlockedRegistry": &abuse.RegistryRefusal{Host: "bad.example"},
		"abuse.ErrEnvLoadsCode":  &abuse.CodeLoadRefusal{Variables: []string{"NODE_OPTIONS"}},
		"planbudget.Refusal":     creditUsedUp(),
		"storage.ErrPoolBusy":    storage.ErrPoolBusy,
		"storage.ErrProjectBusy": storage.ErrProjectBusy,
		"storage.ErrReadFailed":  storage.ReadFailed("the app", errors.New("no answer")),
		"apphost.ErrAppBusy":     apphost.ErrAppBusy, "apphost.ErrAppStatusConflict": apphost.ErrAppStatusConflict,
		"apphost.ErrAppVersionConflict": apphost.ErrAppVersionConflict, "apphost.ErrPreviewsRemain": apphost.ErrPreviewsRemain,
		"apphost.ErrDiskAbovePlan": apphost.ErrDiskAbovePlan, "apphost.ErrLocalRegistryNeedsDigest": apphost.ErrLocalRegistryNeedsDigest,
		"appregistry.ErrInternalImage": appregistry.ErrInternalImage,
		"k8s.ErrAppNotDeployed":        k8s.ErrAppNotDeployed, "k8s.ErrAppNotPaused": k8s.ErrAppNotPaused,
		"k8s.ErrAppPodsRemain": k8s.ErrAppPodsRemain, "k8s.ErrAppImageUnreadable": k8s.ErrAppImageUnreadable,
		"service.ErrAppCapacity": ErrAppCapacity, "service.ErrNoPodSlots": ErrNoPodSlots, "service.ErrServingUnread": ErrServingUnread,
		"service.ErrAppNoSandboxNode": ErrAppNoSandboxNode, "service.ErrOrgTierUnresolved": ErrOrgTierUnresolved,
		"service.ErrAppOverPlan": ErrAppOverPlan, "service.ErrAppDiskDeleteUnconfirmed": ErrAppDiskDeleteUnconfirmed,
		"service.ErrAppDiskUsageAbovePlan": ErrAppDiskUsageAbovePlan, "service.ErrRollbackImageRemoved": ErrRollbackImageRemoved,
		"storagebudget.ErrExceeded": storagebudget.ErrExceeded, "storagebudget.ErrCountFailed": storagebudget.ErrCountFailed,
		"storagebudget.ErrBudgetBusy": storagebudget.ErrBudgetBusy,
		"orgguard.ErrOrgSuspended":    orgguard.ErrOrgSuspended, "orgguard.ErrCheckUnavailable": orgguard.ErrCheckUnavailable,
		"trust.ErrVerificationRequired": &trust.VerificationRequiredError{Message: "verify the account first"},
	}
	const notFound = "not a refusal: the thing is not there"
	const asked = "met while a deploy is asked for, never by a pause, resume or deletion"
	exempt := map[string]string{
		"apphost.ErrAppNotFound": notFound, "apphost.ErrDeployNotFound": notFound,
		"k8s.ErrAppRollout": "lifecycleFailureReason words it", "k8s.ErrAppDiskJob": "lifecycleFailureReason words it",
		"apphost.ErrInvalidImage": asked, "imagedigest.ErrNotPublic": asked, "imagedigest.ErrNoSuchRegistry": asked, "imagedigest.ErrNotFound": asked,
		"imagedigest.ErrDenied": asked, "imagedigest.ErrRateLimited": asked, "imagedigest.ErrUnavailable": asked,
		"service.ErrPlatformDatabaseOlder": "asked for a delete, a restore or a take-back of the project, never for an app",
		"service.ErrOlderNotKnown":         "as service.ErrPlatformDatabaseOlder",
	}
	var names []string
	for file, functions := range waitingWriters {
		names = append(names, namedRefusals(t, file, functions)...)
	}
	for _, name := range []string{"planbudget.Refusal", "abuse.ErrProxyApp", "storage.ErrPoolBusy"} {
		if !slices.Contains(names, name) {
			t.Fatalf("the scan did not see %s: %v", name, names)
		}
	}
	for _, name := range names {
		if _, ok := exempt[name]; ok {
			continue
		}
		refusal, ok := worded[name]
		if !ok {
			t.Errorf("%s: the waiting form words it; give it a sentence here and in CustomerWords", name)
			continue
		}
		chain := errors.Join(fmt.Errorf("step: %w", refusal), errors.New(innerStoreFailure))
		got := lifecycleFailureReason("a1", OperationResume, chain, false)
		if got == "the resume did not complete; try again" || strings.Contains(got, innerStoreFailure) {
			t.Errorf("%s: recorded %q", name, got)
		}
		if words, ok := CustomerWords(chain); !ok || words != got {
			t.Errorf("%s: recorded %q, the customer's sentence is %q (%v)", name, got, words, ok)
		}
	}
}
