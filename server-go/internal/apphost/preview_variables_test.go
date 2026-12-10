package apphost

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func previewParent() *App {
	return &App{
		ID: "app-1", ProjectID: "proj-1", Name: "web", Port: 8080, Image: "registry/web:1",
		Env: []EnvVar{
			literalVar("LOG_LEVEL", "info"),
			literalVar("PUBLIC_URL", "https://prod.example"),
			{Name: "STRIPE_KEY", Kind: KindSecret, Secret: refPtr(AppSecretRef("proj-1", "app-1", "STRIPE_KEY"))},
			{Name: "DATABASE_URL", Kind: KindReference, Reference: &ReferenceTarget{SourceKind: SourceDatabase, SourceName: "main", Variable: "DATABASE_URL"}},
		},
	}
}

func literalVar(name, value string) EnvVar {
	return EnvVar{Name: name, Kind: KindLiteral, Value: &value}
}

func refPtr(ref SecretRef) *SecretRef { return &ref }

func TestValidatePreviewVariables_AcceptsEachShape(t *testing.T) {
	vars := []PreviewVariable{
		{Name: "SENTRY_DSN", From: PreviewFromApp},
		{Name: "LOG_LEVEL", From: PreviewFromOwn, Kind: KindLiteral, Value: str("debug")},
		{Name: "TEST_KEY", From: PreviewFromOwn, Kind: KindSecret},
	}
	if err := ValidatePreviewVariables(vars); err != nil {
		t.Fatalf("a valid set refused: %v", err)
	}
	if err := ValidatePreviewVariables(nil); err != nil {
		t.Fatalf("an empty set is the default and must be valid: %v", err)
	}
}

func TestValidatePreviewVariables_RefusesWhatWouldLeakOrBreak(t *testing.T) {
	long := strings.Repeat("x", MaxPreviewValueBytes+1)
	many := make([]PreviewVariable, MaxPreviewVariables+1)
	for i := range many {
		many[i] = PreviewVariable{Name: fmt.Sprintf("V%d", i), From: PreviewFromApp}
	}
	cases := map[string][]PreviewVariable{
		"bad name":               {{Name: "1bad", From: PreviewFromApp}},
		"empty name":             {{Name: "", From: PreviewFromApp}},
		"duplicate":              {{Name: "A", From: PreviewFromApp}, {Name: "A", From: PreviewFromOwn, Kind: KindLiteral, Value: str("1")}},
		"unknown source":         {{Name: "A", From: "elsewhere"}},
		"own reference":          {{Name: "A", From: PreviewFromOwn, Kind: KindReference}},
		"own without kind":       {{Name: "A", From: PreviewFromOwn}},
		"own literal no value":   {{Name: "A", From: PreviewFromOwn, Kind: KindLiteral}},
		"literal too long":       {{Name: "A", From: PreviewFromOwn, Kind: KindLiteral, Value: &long}},
		"secret carries a value": {{Name: "A", From: PreviewFromOwn, Kind: KindSecret, Value: str("s3cret")}},
		"shared with a value":    {{Name: "A", From: PreviewFromApp, Value: str("x")}},
		"shared with a kind":     {{Name: "A", From: PreviewFromApp, Kind: KindSecret}},
		"too many":               many,
	}
	for name, vars := range cases {
		if err := ValidatePreviewVariables(vars); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestPreviewEnv_NothingNamedIsNothingShared(t *testing.T) {
	built, err := PreviewEnv(previewParent(), "pv-x", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(built.Env) != 0 || len(built.Copies) != 0 {
		t.Fatalf("a preview with no set got %+v", built)
	}
}

func TestPreviewEnv_OnlyWhatIsNamedAndSecretsGoToThePreviewsOwnPath(t *testing.T) {
	built, err := PreviewEnv(previewParent(), "pv-x", []PreviewVariable{
		{Name: "PUBLIC_URL", From: PreviewFromApp},
		{Name: "STRIPE_KEY", From: PreviewFromApp},
		{Name: "LOG_LEVEL", From: PreviewFromOwn, Kind: KindLiteral, Value: str("debug")},
		{Name: "TEST_KEY", From: PreviewFromOwn, Kind: KindSecret},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]EnvVar{}
	for _, variable := range built.Env {
		got[variable.Name] = variable
	}
	if len(got) != 4 || got["PUBLIC_URL"].Value == nil || *got["PUBLIC_URL"].Value != "https://prod.example" || *got["LOG_LEVEL"].Value != "debug" {
		t.Fatalf("env %+v", built.Env)
	}
	if _, leaked := got["DATABASE_URL"]; leaked {
		t.Fatal("an unnamed variable reached the preview")
	}
	for _, name := range []string{"STRIPE_KEY", "TEST_KEY"} {
		if got[name].Kind != KindSecret || *got[name].Secret != AppSecretRef("proj-1", "pv-x", name) {
			t.Errorf("%s must point at the preview app's own vault entry, got %+v", name, got[name])
		}
	}
	want := map[string]SecretRef{
		"STRIPE_KEY": AppSecretRef("proj-1", "app-1", "STRIPE_KEY"),
		"TEST_KEY":   AppPreviewSecretRef("proj-1", "app-1", "TEST_KEY"),
	}
	if len(built.Copies) != 2 {
		t.Fatalf("copies %+v", built.Copies)
	}
	for _, copied := range built.Copies {
		name := copied.To.Path[strings.LastIndex(copied.To.Path, "/")+1:]
		if copied.From != want[name] || copied.To != AppSecretRef("proj-1", "pv-x", name) {
			t.Errorf("copy %+v", copied)
		}
	}
}

func TestPreviewEnv_RefusesToShareADatabaseReferenceOrAMissingVariable(t *testing.T) {
	_, err := PreviewEnv(previewParent(), "pv-x", []PreviewVariable{{Name: "DATABASE_URL", From: PreviewFromApp}})
	if !errors.Is(err, ErrPreviewVariableNotShareable) {
		t.Fatalf("a reference to the production database: err = %v", err)
	}
	_, err = PreviewEnv(previewParent(), "pv-x", []PreviewVariable{{Name: "NOPE", From: PreviewFromApp}})
	if !errors.Is(err, ErrPreviewParentVariableMissing) || !strings.Contains(err.Error(), "NOPE") {
		t.Fatalf("a variable the app lacks: err = %v", err)
	}
}

func TestPreviewEnv_DoesNotAliasTheParentsValues(t *testing.T) {
	parent := previewParent()
	built, err := PreviewEnv(parent, "pv-x", []PreviewVariable{{Name: "LOG_LEVEL", From: PreviewFromApp}})
	if err != nil {
		t.Fatal(err)
	}
	*built.Env[0].Value = "changed"
	if *parent.Env[0].Value != "info" {
		t.Fatal("the preview's value is the parent's pointer: an edit would reach production")
	}
}

func TestAppPreviewSecretRef_LivesBesideTheParentNotUnderTheAppsEnv(t *testing.T) {
	ref := AppPreviewSecretRef("proj-1", "app-1", "TEST_KEY")
	if ref.Path != "projects/proj-1/apps/app-1/preview-env/TEST_KEY" || ref.Key != AppSecretValueKey {
		t.Fatalf("ref %+v", ref)
	}
	if ref == AppSecretRef("proj-1", "app-1", "TEST_KEY") {
		t.Fatal("a preview's own secret must not be the app's")
	}
}

func TestValidatePreviewVariables_RefusesAnOwnLiteralThatNamesASharedVariable(t *testing.T) {
	for _, value := range []string{"${{ shared.DB_PASS }}", "postgres://u:${{shared.DB_PASS}}@h/db", "${{ x ${{ shared.A }}"} {
		vars := []PreviewVariable{{Name: "DATABASE_URL", From: PreviewFromOwn, Kind: KindLiteral, Value: str(value)}}
		if err := ValidatePreviewVariables(vars); !errors.Is(err, ErrPreviewVariableNotShareable) {
			t.Errorf("%q: err = %v, want ErrPreviewVariableNotShareable", value, err)
		}
	}
}

func TestPreviewEnv_RefusesAParentLiteralThatNamesASharedVariable(t *testing.T) {
	parent := previewParent()
	parent.Env = append(parent.Env, literalVar("DB_URL", "postgres://app:${{ shared.DB_PASS }}@db/app"))
	_, err := PreviewEnv(parent, "pv-x", []PreviewVariable{{Name: "DB_URL", From: PreviewFromApp}})
	if !errors.Is(err, ErrPreviewVariableNotShareable) {
		t.Fatalf("err = %v, want ErrPreviewVariableNotShareable", err)
	}
}
