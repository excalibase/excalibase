package k8s

import (
	"errors"
	"sort"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

func sharedApp(env ...apphost.EnvVar) *apphost.App {
	app := minimalApp()
	app.Env = env
	return app
}

func renderedEnv(t *testing.T, workload *AppWorkload) map[string]corev1.EnvVar {
	t.Helper()
	env := map[string]corev1.EnvVar{}
	for _, variable := range workload.Deployment.Spec.Template.Spec.Containers[0].Env {
		env[variable.Name] = variable
	}
	return env
}

func TestRenderAppWorkloadExpandsASharedReferenceIntoTheEnvSecret(t *testing.T) {
	resolver := newSharedResolver(map[string]string{"STRIPE_KEY": "sk_shared_1", "REGION": "eu"})
	app := sharedApp(
		apphost.EnvVar{Name: "BILLING_URL", Kind: apphost.KindLiteral, Value: literal("https://pay.test/${{ shared.REGION }}?k=${{shared.STRIPE_KEY}}")},
		apphost.EnvVar{Name: "LOG_LEVEL", Kind: apphost.KindLiteral, Value: literal("debug")},
	)
	workload := mustRender(t, app, resolver)
	env := renderedEnv(t, workload)

	if ref := env["BILLING_URL"].ValueFrom; env["BILLING_URL"].Value != "" || ref == nil || ref.SecretKeyRef == nil {
		t.Fatalf("a value that holds a shared value is a secretKeyRef, got %+v", env["BILLING_URL"])
	}
	if got := string(workload.EnvSecret.Data["BILLING_URL"]); got != "https://pay.test/eu?k=sk_shared_1" {
		t.Errorf("env Secret holds %q", got)
	}
	if env["LOG_LEVEL"].Value != "debug" {
		t.Errorf("a value with no reference stays a plain value, got %+v", env["LOG_LEVEL"])
	}
	for _, variable := range workload.Deployment.Spec.Template.Spec.Containers[0].Env {
		if strings.Contains(variable.Value, "sk_shared_1") {
			t.Errorf("the Deployment carries a shared value in %s", variable.Name)
		}
	}
}

func TestRenderAppWorkloadExpandsASharedReferenceInASecretVariable(t *testing.T) {
	resolver := newSharedResolver(map[string]string{"DB_PASS": "p4ss"})
	ref := apphost.AppSecretRef("proj-abc", "app-01H", "DB_PASSWORD")
	resolver.valueFor = map[string]string{ref.Path: "postgres://u:${{shared.DB_PASS}}@h/db"}
	app := sharedApp(apphost.EnvVar{Name: "DB_PASSWORD", Kind: apphost.KindSecret, Secret: &ref})
	workload := mustRender(t, app, resolver)
	if got := string(workload.EnvSecret.Data["DB_PASSWORD"]); got != "postgres://u:p4ss@h/db" {
		t.Errorf("a credential-named variable sealed to the vault still resolves its reference, got %q", got)
	}
}

func TestRenderAppWorkloadRefusesAnUnknownSharedName(t *testing.T) {
	app := sharedApp(apphost.EnvVar{Name: "TOKEN", Kind: apphost.KindLiteral, Value: literal("${{shared.NOPE}}")})
	_, err := RenderAppWorkload(testNamespace, app, newResolver(), testRenderOptions)
	if !errors.Is(err, ErrRenderApp) || !errors.Is(err, apphost.ErrSharedVariableUnknown) {
		t.Fatalf("err = %v, want a render refusal for the unknown name", err)
	}
	for _, want := range []string{`"TOKEN"`, `"NOPE"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not name %s: %v", want, err)
		}
	}
}

func TestRenderAppWorkloadRefusesAMalformedSharedReference(t *testing.T) {
	app := sharedApp(apphost.EnvVar{Name: "TOKEN", Kind: apphost.KindLiteral, Value: literal("${{shared.}}")})
	if _, err := RenderAppWorkload(testNamespace, app, newResolver(), testRenderOptions); !errors.Is(err, apphost.ErrSharedReferenceInvalid) {
		t.Fatalf("err = %v", err)
	}
}

func TestRenderAppWorkloadRefusesASharedReferenceWithoutAResolver(t *testing.T) {
	app := sharedApp(apphost.EnvVar{Name: "TOKEN", Kind: apphost.KindLiteral, Value: literal("${{shared.A}}")})
	if _, err := RenderAppWorkload(testNamespace, app, nil, testRenderOptions); !errors.Is(err, ErrRenderApp) {
		t.Fatalf("err = %v", err)
	}
}

func TestRenderAppWorkloadAsksNothingOfASharedStoreForAValueWithNoReference(t *testing.T) {
	resolver := newSharedResolver(nil)
	app := sharedApp(apphost.EnvVar{Name: "A", Kind: apphost.KindLiteral, Value: literal("${{ github.actor }}")})
	env := renderedEnv(t, mustRender(t, app, resolver))
	if env["A"].Value != "${{ github.actor }}" || len(resolver.asked) != 0 {
		t.Errorf("A = %+v, asked %v", env["A"], resolver.asked)
	}
}

func TestRenderAppWorkloadTheAppsOwnVariableIsNotReplacedByAShared(t *testing.T) {
	resolver := newSharedResolver(map[string]string{"API_URL": "https://shared.test"})
	app := sharedApp(apphost.EnvVar{Name: "API_URL", Kind: apphost.KindLiteral, Value: literal("https://own.test")})
	env := renderedEnv(t, mustRender(t, app, resolver))
	if env["API_URL"].Value != "https://own.test" || len(resolver.asked) != 0 {
		t.Errorf("API_URL = %+v: nothing is injected implicitly", env["API_URL"])
	}
}

// sharedResolver is the test resolver with a project's shared variables, and a record of what was asked.
type sharedResolver struct {
	*fakeResolver
	shared map[string]string
	asked  []string
}

func newSharedResolver(shared map[string]string) *sharedResolver {
	return &sharedResolver{fakeResolver: newResolver(), shared: shared}
}

func (s *sharedResolver) ResolveShared(_, name string) (string, error) {
	s.asked = append(s.asked, name)
	if value, found := s.shared[name]; found {
		return value, nil
	}
	return "", apphost.ErrSharedVariableUnknown
}

// The other test resolvers hold no shared variables.
func (f *fakeResolver) ResolveShared(string, string) (string, error) {
	return "", apphost.ErrSharedVariableUnknown
}

func (b *brokenResolver) ResolveShared(string, string) (string, error) { return "", nil }

func TestRenderAppWorkloadNeverGivesAPreviewAProductionSharedValue(t *testing.T) {
	previewID := apphost.PreviewAppID("abc")
	ref := apphost.AppSecretRef("proj-abc", previewID, "STRIPE_KEY")
	for name, declared := range map[string]apphost.EnvVar{
		"literal": {Name: "DB", Kind: apphost.KindLiteral, Value: literal("postgres://u:${{ shared.DB_PASS }}@h/db")},
		"secret":  {Name: "STRIPE_KEY", Kind: apphost.KindSecret, Secret: &ref},
	} {
		resolver := newSharedResolver(map[string]string{"DB_PASS": "prod-pass"})
		resolver.valueFor = map[string]string{ref.Path: "${{shared.DB_PASS}}"}
		app := sharedApp(declared)
		app.ID, app.Name, app.PreviewOf = previewID, previewTestName, "app-01H"
		_, err := RenderAppWorkload(testNamespace, app, resolver, testRenderOptions)
		if !errors.Is(err, ErrRenderApp) || !errors.Is(err, apphost.ErrPreviewVariableNotShareable) {
			t.Errorf("%s: err = %v, want a render refusal", name, err)
		}
		if len(resolver.asked) != 0 {
			t.Errorf("%s: a preview read shared variables: %v", name, resolver.asked)
		}
	}
}

func TestRenderAppWorkloadListsEachResolvedSharedValueForScrubbing(t *testing.T) {
	resolver := newSharedResolver(map[string]string{"DB_PASS": "p4ss", "REGION": "eu"})
	app := sharedApp(
		apphost.EnvVar{Name: "URL", Kind: apphost.KindLiteral, Value: literal("postgres://u:${{shared.DB_PASS}}@h/${{shared.REGION}}")},
		apphost.EnvVar{Name: "PASS", Kind: apphost.KindLiteral, Value: literal("${{shared.DB_PASS}}")},
	)
	workload := mustRender(t, app, resolver)
	got := append([]string(nil), workload.SharedValues...)
	sort.Strings(got)
	if strings.Join(got, ",") != "eu,p4ss" {
		t.Errorf("SharedValues = %v, want each distinct resolved value once", got)
	}
}
