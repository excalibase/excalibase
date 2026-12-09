package features

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestStatic_EveryFeatureIsOffUnlessSwitchedOn(t *testing.T) {
	flags := NewStatic()
	for _, feature := range All() {
		if flags.Enabled(context.Background(), feature) {
			t.Errorf("%s must default to off", feature)
		}
	}
}

func TestStatic_OnlyTheNamedFeaturesAreOn(t *testing.T) {
	flags := NewStatic(AuthOAuth)
	if !flags.Enabled(context.Background(), AuthOAuth) {
		t.Error("authoauth was switched on")
	}
	if flags.Enabled(context.Background(), AuthOTP) {
		t.Error("authotp was not switched on")
	}
}

func TestStatic_AnUndeclaredFeatureIsNeverOn(t *testing.T) {
	if NewStatic(Feature("timetravel")).Enabled(context.Background(), Feature("timetravel")) {
		t.Error("only declared features can be switched on")
	}
}

func TestEnabled_NilFlagsMeanEverythingOff(t *testing.T) {
	if Enabled(context.Background(), nil, AuthOAuth) {
		t.Error("no flags means no new features")
	}
}

func TestAll_NamesAreUniqueAndLowercase(t *testing.T) {
	seen := map[Feature]bool{}
	for _, feature := range All() {
		if seen[feature] {
			t.Errorf("%s declared twice", feature)
		}
		seen[feature] = true
		for i, c := range feature {
			letter := c >= 'a' && c <= 'z'
			if !letter && (i == 0 || (c != '_' && (c < '0' || c > '9'))) {
				t.Errorf("%s: feature names are a lowercase letter then letters, digits or underscores, as Studio reads them", feature)
			}
		}
	}
	if !seen[AuthOAuth] || !seen[AuthOTP] {
		t.Error("authoauth and authotp are declared")
	}
}

func TestAll_RetiredFlagsAreGoneAndStillReportedOn(t *testing.T) {
	declared := map[string]bool{}
	for _, feature := range All() {
		declared[string(feature)] = true
	}
	got := Snapshot(context.Background(), NewStatic())
	for _, name := range Retired {
		if declared[name] {
			t.Errorf("%s was removed (EXC-902) and must not be declared", name)
		}
		if !got[name] {
			t.Errorf("snapshot reports retired %s as %v, want true so clients that read it still see it on", name, got[name])
		}
	}
	if len(Retired) != 13 {
		t.Errorf("retired = %d names, want the 13 of EXC-902 part 1", len(Retired))
	}
}

func TestSnapshot_ReportsEveryDeclaredFeature(t *testing.T) {
	got := Snapshot(context.Background(), NewStatic(AuthOTP))
	if len(got) != len(All())+len(Retired) {
		t.Fatalf("snapshot names %d features, %d are declared and %d retired", len(got), len(All()), len(Retired))
	}
	if got[string(AuthOAuth)] || !got[string(AuthOTP)] {
		t.Errorf("snapshot: %v", got)
	}
}

func TestRequire_AnswersNotFoundWhenOff(t *testing.T) {
	reached := false
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true })
	rec := httptest.NewRecorder()
	Require(NewStatic(), AuthOAuth)(next).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/mcp", nil))
	if rec.Code != http.StatusNotFound || reached {
		t.Fatalf("off: %d, reached=%v", rec.Code, reached)
	}
}

func TestRequire_PassesThroughWhenOn(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	rec := httptest.NewRecorder()
	Require(NewStatic(AuthOAuth), AuthOAuth)(next).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/mcp", nil))
	if rec.Code != http.StatusTeapot {
		t.Fatalf("on: %d", rec.Code)
	}
}

func TestS3IsDeclaredAndOffByDefault(t *testing.T) {
	declared := false
	for _, feature := range All() {
		declared = declared || feature == S3
	}
	if !declared || S3 != "s3" {
		t.Fatal("s3 is a declared feature named s3")
	}
	if NewStatic().Enabled(context.Background(), S3) {
		t.Fatal("s3 ships dark")
	}
}

func TestWhenOnAppliesTheMiddlewareOnlyWhileTheFeatureIsOn(t *testing.T) {
	refuse := func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) })
	}
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	for _, tc := range []struct {
		flags Flags
		want  int
	}{{NewStatic(AuthOAuth), http.StatusForbidden}, {NewStatic(), http.StatusOK}} {
		w := httptest.NewRecorder()
		WhenOn(tc.flags, AuthOAuth, refuse)(ok).ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/", nil))
		if w.Code != tc.want {
			t.Errorf("status = %d, want %d", w.Code, tc.want)
		}
	}
}

func TestWhenAnyOnAppliesTheMiddlewareWhileEitherFeatureIsOn(t *testing.T) {
	refuse := func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) })
	}
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	either := []Feature{AuthOAuth, AuthOTP}
	for _, tc := range []struct {
		flags Flags
		want  int
	}{{NewStatic(AuthOTP), http.StatusForbidden}, {NewStatic(AuthOAuth), http.StatusForbidden}, {NewStatic(AuthHooks), http.StatusOK}} {
		w := httptest.NewRecorder()
		WhenAnyOn(tc.flags, either, refuse)(ok).ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/", nil))
		if w.Code != tc.want {
			t.Errorf("status = %d, want %d", w.Code, tc.want)
		}
	}
}

// EXC-662: end-user account self-service ships dark and Studio is told its state.
func TestAll_DeclaresAuthUser(t *testing.T) {
	if AuthUser != "authuser" {
		t.Errorf("auth user feature = %q", AuthUser)
	}
	if _, listed := Snapshot(context.Background(), NewStatic())[string(AuthUser)]; !listed {
		t.Error("authuser is not reported to Studio")
	}
	if !NewStatic(AuthUser).Enabled(context.Background(), AuthUser) {
		t.Error("authuser cannot be switched on")
	}
}

// EXC-662: end-user auth hooks ship dark and Studio is told their state.
func TestAll_DeclaresAuthHooks(t *testing.T) {
	if AuthHooks != "authhooks" {
		t.Errorf("auth hooks feature = %q", AuthHooks)
	}
	if _, listed := Snapshot(context.Background(), NewStatic())[string(AuthHooks)]; !listed {
		t.Error("authhooks is not reported to Studio")
	}
	if !NewStatic(AuthHooks).Enabled(context.Background(), AuthHooks) {
		t.Error("authhooks cannot be switched on")
	}
}

// EXC-662: end-user TOTP MFA ships dark and Studio is told its state.
func TestAll_DeclaresAuthMFA(t *testing.T) {
	if AuthMFA != "authmfa" {
		t.Errorf("auth mfa feature = %q", AuthMFA)
	}
	if _, listed := Snapshot(context.Background(), NewStatic())[string(AuthMFA)]; !listed {
		t.Error("authmfa is not reported to Studio")
	}
	if !NewStatic(AuthMFA).Enabled(context.Background(), AuthMFA) {
		t.Error("authmfa cannot be switched on")
	}
}

// EXC-669: the template catalog ships dark and Studio is told its state.
func TestAll_DeclaresTemplateCatalog(t *testing.T) {
	if TemplateCatalog != "templatecatalog" {
		t.Errorf("template catalog feature = %q", TemplateCatalog)
	}
	if _, listed := Snapshot(context.Background(), NewStatic())[string(TemplateCatalog)]; !listed {
		t.Error("templatecatalog is not reported to Studio")
	}
	if !NewStatic(TemplateCatalog).Enabled(context.Background(), TemplateCatalog) {
		t.Error("templatecatalog cannot be switched on")
	}
}

func TestFunctionInvokeIsDeclaredAndOffByDefault(t *testing.T) {
	declared := false
	for _, feature := range All() {
		declared = declared || feature == FunctionInvoke
	}
	if !declared || FunctionInvoke != "functioninvoke" {
		t.Fatalf("FunctionInvoke = %q, declared %v", FunctionInvoke, declared)
	}
	if NewStatic().Enabled(context.Background(), FunctionInvoke) {
		t.Fatal("FunctionInvoke is on by default")
	}
}

func TestRequireAny_PassesWhenAnyOfTheFeaturesIsOn(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	cases := map[string]struct {
		flags Flags
		want  int
	}{
		"first on":  {NewStatic(DBHA), http.StatusTeapot},
		"second on": {NewStatic(PlanBudget), http.StatusTeapot},
		"none on":   {NewStatic(AuthHooks), http.StatusNotFound},
		"no flags":  {nil, http.StatusNotFound},
	}
	for name, tc := range cases {
		rec := httptest.NewRecorder()
		RequireAny(tc.flags, DBHA, PlanBudget)(next).ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/copies", nil))
		if rec.Code != tc.want {
			t.Errorf("%s: status %d, want %d", name, rec.Code, tc.want)
		}
	}
}
