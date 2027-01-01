package service

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/abuse"
	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
	"github.com/excalibase/provisioning-poc/internal/trust"
)

// refusalSources are the files whose errors an app route or a stored reason of an app can carry.
var refusalSources = map[string][]string{
	"abuse": {"*.go"}, "apphost": {"*.go"}, "dockerapps": {"*.go"}, "domain": {"refusal.go"}, "imagedigest": {"*.go"},
	"k8s": {"app*.go", "volume_growth.go"}, "orgguard": {"*.go"}, "planbudget": {"*.go"}, "storagebudget": {"*.go"}, "trust": {"*.go"},
	"service": {"app_*.go", "image_unread.go", "deploy_failure_reason.go"},
}

// declaredRefusals reads the source for every package-level error value and every type with an Error method.
func declaredRefusals(t *testing.T) []string {
	t.Helper()
	var found []string
	for pkg, patterns := range refusalSources {
		for _, pattern := range patterns {
			files, err := filepath.Glob(filepath.Join("..", pkg, pattern))
			if err != nil || len(files) == 0 {
				t.Fatalf("%s/%s: no files (%v)", pkg, pattern, err)
			}
			for _, file := range files {
				if !strings.HasSuffix(file, "_test.go") {
					found = append(found, refusalsIn(t, pkg, file)...)
				}
			}
		}
	}
	slices.Sort(found)
	return slices.Compact(found)
}

func refusalsIn(t *testing.T, pkg, file string) []string {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, decl := range parsed.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv != nil && d.Name.Name == "Error" {
				receiver := d.Recv.List[0].Type
				if star, ok := receiver.(*ast.StarExpr); ok {
					receiver = star.X
				}
				found = append(found, pkg+"."+receiver.(*ast.Ident).Name)
			}
		case *ast.GenDecl:
			if d.Tok == token.VAR {
				found = append(found, errorValues(pkg, d)...)
			}
		}
	}
	return found
}

func errorValues(pkg string, decl *ast.GenDecl) []string {
	var found []string
	for _, spec := range decl.Specs {
		values := spec.(*ast.ValueSpec)
		for i, value := range values.Values {
			call, ok := value.(*ast.CallExpr)
			if !ok {
				continue
			}
			selector, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				continue
			}
			if from, ok := selector.X.(*ast.Ident); ok && (from.Name == "errors" && selector.Sel.Name == "New" ||
				from.Name == "fmt" && selector.Sel.Name == "Errorf") {
				found = append(found, pkg+"."+values.Names[i].Name)
			}
		}
	}
	return found
}

// Why an error declared in those files has no sentence of its own to keep.
const (
	ownRoute    = "only its own route answers it, with its own text; no deploy, switch or resume meets it"
	internalUse = "a fault of the platform or its operator, or a signal between functions: nothing for the customer to do"
	viaValidate = "reaches a deploy only through app.Validate, whose words are kept (TestASettingTheRenderRefusesIsNamed)"
	viaOther    = "worded by another entry here"
)

var silentRefusals = map[string][]string{
	ownRoute: {"abuse.EmailRefusal", "abuse.ErrEmailRefused", "abuse.ErrSignupRateLimited", "abuse.ErrSignupUnavailable", "apphost.AppLimitError", "apphost.DomainLimitError", "apphost.ErrAppLimitReached", "apphost.ErrAppNameTaken", "apphost.ErrAppNotFound",
		"apphost.ErrBadPreviewLabel", "apphost.ErrDeployNotFound", "apphost.ErrDomainClaimed", "apphost.ErrDomainExists",
		"apphost.ErrDomainNotFound", "apphost.ErrInvalidDomain", "apphost.ErrNoPreviewOfService", "apphost.ErrPreviewAppPath",
		"apphost.ErrPreviewParentGone", "apphost.ErrPreviewParentVariableMissing", "apphost.ErrPrivateRegistry", "apphost.ErrProjectLeaving", "apphost.ErrReservedEnvName", "apphost.ErrUnresolvedReference",
		"dockerapps.ErrPrivateNetworkFixed", "service.ErrAppDiskSameSize", "service.ErrAppNetworkProjectNotFound", "service.ErrAppNetworkUnsupported",
		"service.ErrAppNotRunning", "service.ErrDomainNotPointed", "service.ErrDomainOnInternalService", "service.ErrImageTooLarge",
		"service.ErrRegistryFull", "service.ErrSpoolFull", "service.ErrSpoolTooSmall", "service.ErrSwitchBackOff",
		"service.ErrTemplateNetworkNeedsAdmin", "service.ErrTemplateNetworkUnconfirmed", "service.ErrTemplateNotFound",
		"service.ErrTemplateProjectNotFound", "service.ErrTemplateRefused", "service.RegistryFullError", "service.TemplateFailedError",
		"service.TemplateRefusedError", "service.TemplateRollbackError", "trust.ErrAdminHold", "trust.ErrAlreadyVerified",
		"trust.ErrBackfillCutoffMismatch", "trust.ErrBackfillMissing", "trust.ErrEmailNotVerified", "trust.ErrGitHubClaimed",
		"trust.ErrInvalidRecord", "trust.ErrUnresolved", "trust.ErrVerifyOff", "trust.TooSoonError"},
	internalUse: {"apphost.ErrNothingToStart", "apphost.ErrProjectNotServable", "apphost.ErrProjectNotYet", "apphost.ErrStoppedByAnother", "apphost.ErrStartFailed", "apphost.ErrStartRefused", "dockerapps.ErrEgressLimiterUnavailable", "dockerapps.ErrFunctionPortsUnguarded", "dockerapps.ErrNoFunctionSandbox",
		"dockerapps.ErrUsernsPoolFull", "k8s.ErrAppDiskInUse", "k8s.ErrAppDiskJob", "k8s.ErrAppDiskNotCreated", "k8s.ErrAppImagePull",
		"k8s.ErrAppRollout", "k8s.ErrClusterIssuerNotReady", "k8s.ErrNoCertificate", "k8s.ErrPrepareSwitch", "k8s.ErrRenderApp",
		"k8s.ErrTrafficMovedRouteNotWritten", "planbudget.ErrUnknownKind", "planbudget.ErrUnrecordedSize", "k8s.PodRefusedError", "k8s.PortSilentError", "k8s.errAlreadySlotted", "k8s.errNothingToClose",
		"service.errAppGoneMidBuild", "service.errArchiveRefused", "service.errClaimLost", "service.errNoCanaryRuntime",
		"service.errNoCodeLoad", "service.errNothingToStop", "service.errNoImageResolver", "service.errNoPreviewVariables", "service.errNoVault",
		"service.errPromoteMoved", "service.errWatchOutdated", "service.shownError", "trust.ErrContainerGateOff"},
	viaValidate: {"apphost.ErrCanaryPercentUnreachable", "apphost.ErrEnvValueControlCharacter", "apphost.ErrInvalidImage"},
	viaOther: {"abuse.ErrBlockedRegistry", "abuse.ErrEnvLoadsCode", "abuse.ErrProxyApp",
		"apphost.ErrSharedVariableUnknown", "apphost.ErrPreviewVariableNotShareable", "imagedigest.ErrDenied",
		"imagedigest.ErrNoSuchRegistry", "imagedigest.ErrNotFound", "imagedigest.ErrNotPublic", "imagedigest.ErrRateLimited", "imagedigest.ErrUnavailable",
		"imagedigest.ErrUnusable", "storagebudget.countError", "trust.ErrVerificationRequired", "service.imageUnreadError"},
}

// wordedRefusals is one of every error with words for the customer, and the words.
func wordedRefusals() map[string]error {
	return map[string]error{
		"abuse.CodeLoadRefusal": &abuse.CodeLoadRefusal{Variables: []string{"NODE_OPTIONS"}},
		"abuse.ProxyRefusal":    &abuse.ProxyRefusal{},
		"abuse.RegistryRefusal": &abuse.RegistryRefusal{Host: "bad.example"},
		"planbudget.Refusal":    creditUsedUp(),
		"apphost.ErrAppBusy":    apphost.ErrAppBusy, "apphost.ErrAppStatusConflict": apphost.ErrAppStatusConflict,
		"apphost.ErrAppVersionConflict": apphost.ErrAppVersionConflict, "apphost.ErrDiskAbovePlan": apphost.ErrDiskAbovePlan,
		"apphost.ErrInvalidDisk": apphost.ErrInvalidDisk, "apphost.ErrLocalRegistryNeedsDigest": apphost.ErrLocalRegistryNeedsDigest,
		"apphost.ErrNoRoute": apphost.ErrNoRoute, "apphost.ErrPreviewsRemain": apphost.ErrPreviewsRemain,
		"apphost.ErrSharedReferenceInvalid": apphost.ErrSharedReferenceInvalid, "domain.Refusal": domain.Say("a sentence of the refusing code"),
		"k8s.ErrAppDiskBusy": k8s.ErrAppDiskBusy, "k8s.ErrAppDiskNotExpandable": k8s.ErrAppDiskNotExpandable,
		"k8s.ErrAppDiskUsageUnavailable": k8s.ErrAppDiskUsageUnavailable, "k8s.ErrAppImageUnreadable": k8s.ErrAppImageUnreadable,
		"k8s.ErrAppNotDeployed": k8s.ErrAppNotDeployed, "k8s.ErrAppNotPaused": k8s.ErrAppNotPaused,
		"k8s.ErrAppPodsRemain": k8s.ErrAppPodsRemain, "k8s.ErrCanaryRunning": k8s.ErrCanaryRunning,
		"k8s.ErrNoVolumeRoom": k8s.ErrNoVolumeRoom, "k8s.ErrUnsupportedWorkload": k8s.ErrUnsupportedWorkload,
		"orgguard.ErrCheckUnavailable": orgguard.ErrCheckUnavailable, "orgguard.ErrOrgSuspended": orgguard.ErrOrgSuspended,
		"service.ErrAppCapacity": ErrAppCapacity, "service.ErrAppDiskBelowUsage": ErrAppDiskBelowUsage,
		"service.ErrAppDiskDeleteUnconfirmed": ErrAppDiskDeleteUnconfirmed, "service.ErrAppDiskLowerNeedsStop": ErrAppDiskLowerNeedsStop,
		"service.ErrAppDiskUsageAbovePlan": ErrAppDiskUsageAbovePlan, "service.ErrAppHasNoDisk": ErrAppHasNoDisk,
		"service.ErrAppNoSandboxNode": ErrAppNoSandboxNode, "service.ErrAppOverPlan": ErrAppOverPlan,
		"service.ErrCanaryNotRunning": ErrCanaryNotRunning, "service.ErrCanaryOff": ErrCanaryOff,
		"service.ErrDatabaseNameAmbiguous": domain.Say(ErrDatabaseNameAmbiguous.Error()),
		"service.ErrRollbackImageRemoved":  ErrRollbackImageRemoved, "service.ErrServingUnread": ErrServingUnread, "service.ErrSwitchBackDeployRunning": ErrSwitchBackDeployRunning,
		"service.ErrSwitchBackExpired": ErrSwitchBackExpired, "service.ErrSwitchBackInvalid": ErrSwitchBackInvalid,
		"service.ErrSwitchBackNoStandby": ErrSwitchBackNoStandby, "service.ErrSwitchBackRestartRefused": ErrSwitchBackRestartRefused,
		"service.ErrSwitchBackRouteNotWritten": ErrSwitchBackRouteNotWritten, "service.ErrSwitchBackShapeDiffers": ErrSwitchBackShapeDiffers,
		"service.ErrSwitchBackTooOften": ErrSwitchBackTooOften, "service.SecretGoneError": &SecretGoneError{Names: []string{"API_KEY"}},
		"service.deployStartingError": deployStartingError{}, "service.errGreenWithDisk": errGreenWithDisk,
		"service.errNoAppNamespace": errNoAppNamespace, "service.errPullAuthChanged": errPullAuthChanged,
		"service.overPlanError": &overPlanError{tier: "FREE", allowed: 1}, "service.said": said("a sentence of this package"),
		"service.unrecordedSwitch": UnrecordedSwitch(errors.New("")), "storagebudget.ErrBudgetBusy": storagebudget.ErrBudgetBusy,
		"storagebudget.ErrCountFailed": storagebudget.ErrCountFailed, "storagebudget.ErrExceeded": storagebudget.ErrExceeded,
		"storagebudget.ExceededError":     &storagebudget.ExceededError{},
		"trust.ErrCheckUnavailable":       trust.ErrCheckUnavailable,
		"trust.VerificationRequiredError": &trust.VerificationRequiredError{Message: "verify the account first"},
	}
}

// A new error in the app's code is red here until it has its sentence or a reason to have none.
func TestEveryDeclaredRefusalIsAccountedFor(t *testing.T) {
	var listed []string
	for _, names := range silentRefusals {
		listed = append(listed, names...)
	}
	for name := range wordedRefusals() {
		listed = append(listed, name)
	}
	slices.Sort(listed)
	declared := declaredRefusals(t)
	for _, name := range declared {
		if !slices.Contains(listed, name) {
			t.Errorf("%s is declared and not accounted for", name)
		}
	}
	for _, name := range listed {
		if !slices.Contains(declared, name) {
			t.Errorf("%s is listed and no longer declared", name)
		}
	}
}

// Every worded refusal comes through to the answer (CustomerWords, all writeRefusal prints) and to the stored
// reason, also wrapped and joined to an error that names inner things, which stays out.
func TestEveryWordedRefusalKeepsItsSentence(t *testing.T) {
	for name, refusal := range wordedRefusals() {
		want := refusal.Error()
		var worded interface{ CustomerSentence() string }
		if errors.As(refusal, &worded) {
			want = worded.CustomerSentence()
		}
		if name == "service.ErrDatabaseNameAmbiguous" {
			want = ErrDatabaseNameAmbiguous.Error()
		}
		chain := errors.Join(fmt.Errorf("step: %w", refusal), errors.New(innerStoreFailure))
		if words, ok := CustomerWords(chain); !ok || words != want {
			t.Errorf("%s: the answer reads %q, want %q", name, words, want)
		}
		if got := customerReason("dep-1", chain, false); got != want {
			t.Errorf("%s: the stored reason reads %q, want %q", name, got, want)
		}
	}
}

// What an empty error says is nothing for the customer: they read the fixed sentence with a reference.
func TestAnEmptyErrorReadsAsTheUnknownFailure(t *testing.T) {
	for _, err := range []error{errors.New(""), errors.Join(errors.New(""), errors.New(innerStoreFailure))} {
		if words, ok := CustomerWords(err); ok {
			t.Errorf("words for an unknown error: %q", words)
		}
		if got := customerReason("dep-1", err, false); got != unknownFailure("dep-1") {
			t.Errorf("stored %q", got)
		}
	}
}

// A setting stored before a rule, or above a smaller plan, is refused when the workload is rendered: the
// customer reads which setting, as before.
func TestASettingTheRenderRefusesIsNamed(t *testing.T) {
	for want, change := range map[string]func(*apphost.App){
		"replicas must be between": func(a *apphost.App) { a.Replicas = 1000 },
		"must not contain control characters": func(a *apphost.App) {
			value := "a\x00b"
			a.Env = []apphost.EnvVar{{Name: "GREETING", Kind: apphost.KindLiteral, Value: &value}}
		},
	} {
		app := sampleDeployApp()
		change(app)
		_, err := k8s.RenderAppWorkload("proj-p1", app, nil,
			k8s.AppRenderOptions{RuntimeClass: "gvisor", DeployID: "dep-1", TmpPercent: 25})
		if !errors.Is(err, k8s.ErrRenderApp) {
			t.Fatalf("%s: %v", want, err)
		}
		got := customerReason("dep-1", err, false)
		if !strings.Contains(got, want) || strings.Contains(got, "render app workload") {
			t.Errorf("%s: stored %q", want, got)
		}
	}
}

// The real path of the review: the window ended, the caller allows a restart, the old version used a secret
// that is gone.
func TestRestartOfAVersionWhoseSecretIsGoneNamesTheVariable(t *testing.T) {
	svc, deploys, kube, app, first, _ := afterTheWindow(t)
	withSecrets, _, _, _, _ := envDeployFixture(t)
	svc.resolver = withSecrets.resolver
	gone := apphost.AppSecretRef(app.ProjectID, app.ID, "REMOVED_KEY")
	deploys.edit(first, func(d *apphost.Deploy) {
		d.Config.Env = []apphost.EnvVar{{Name: "REMOVED_KEY", Kind: apphost.KindSecret, Secret: &gone}}
	})
	_, err := restartResult(svc, app, first, true)
	words, _ := CustomerWords(err)
	if !strings.Contains(words, "REMOVED_KEY") {
		t.Errorf("the customer is not told which variable to set again: %q from %v", words, err)
	}
	if called(kube, "Slot:apply") {
		t.Error("a deploy was started")
	}
}
