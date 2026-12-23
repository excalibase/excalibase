package sitebuilds

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// envApps is an app with one of each kind of variable.
type envApps struct{}

func (envApps) Get(projectID, id string) (*apphost.App, error) {
	if projectID != testProject || id != testApp {
		return nil, nil
	}
	value := "info"
	secret := apphost.AppSecretRef(projectID, id, "STRIPE_KEY")
	return &apphost.App{ID: id, ProjectID: projectID, Name: "api", Env: []apphost.EnvVar{
		{Name: "LOG_LEVEL", Kind: apphost.KindLiteral, Value: &value},
		{Name: "STRIPE_KEY", Kind: apphost.KindSecret, Secret: &secret},
		{Name: "DATABASE_URL", Kind: apphost.KindReference, Reference: &apphost.ReferenceTarget{SourceKind: apphost.SourceDatabase, SourceName: "main", Variable: "DATABASE_URL"}},
	}}, nil
}

// memoryPreviewVault keeps preview secret values by path.
type memoryPreviewVault struct {
	values  map[string]string
	putErr  error
	deleted []string
}

func (v *memoryPreviewVault) PutPreviewSecret(ref apphost.SecretRef, value string) error {
	if v.putErr != nil {
		return v.putErr
	}
	v.values[ref.Path] = value
	return nil
}

func (v *memoryPreviewVault) DeletePreviewSecret(ref apphost.SecretRef) error {
	delete(v.values, ref.Path)
	v.deleted = append(v.deleted, ref.Path)
	return nil
}

func variablesBed(t *testing.T) (*testBed, *memoryPreviewVault) {
	t.Helper()
	vault := &memoryPreviewVault{values: map[string]string{}}
	bed := newTestBed(true)
	bed.service.EnableApps(AppSupport{Apps: envApps{}, Limits: fakeLimits{}, Files: bed.provider, PreviewSecrets: vault})
	bed.connectApp(AppSettings{})
	return bed, vault
}

func text(value string) *string { return &value }

func TestSetAppPreviewVariables_StoresTheSetAndNeverReturnsASecret(t *testing.T) {
	bed, vault := variablesBed(t)
	ctx := context.Background()
	settings, err := bed.service.SetAppPreviewVariables(ctx, testProject, testApp, []PreviewVariableInput{
		{Name: "LOG_LEVEL", From: apphost.PreviewFromApp},
		{Name: "TEST_KEY", From: apphost.PreviewFromOwn, Kind: apphost.KindSecret, Value: text("s3cret")},
		{Name: "MODE", From: apphost.PreviewFromOwn, Kind: apphost.KindLiteral, Value: text("preview")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(settings.Variables) != 3 {
		t.Fatalf("variables %+v", settings.Variables)
	}
	for _, variable := range settings.Variables {
		if variable.Kind == apphost.KindSecret && variable.Value != nil {
			t.Fatalf("a secret came back with its value: %+v", variable)
		}
	}
	if vault.values[apphost.AppPreviewSecretRef(testProject, testApp, "TEST_KEY").Path] != "s3cret" {
		t.Fatalf("the secret is not in the vault: %v", vault.values)
	}
	read, err := bed.service.AppPreviewSettings(ctx, testProject, testApp)
	if err != nil || len(read.Variables) != 3 {
		t.Fatalf("read back: %+v %v", read, err)
	}
}

func TestSetAppPreviewVariables_ASecretWithNoValueKeepsTheStoredOneOrIsRefused(t *testing.T) {
	bed, vault := variablesBed(t)
	ctx := context.Background()
	var input *InputError
	secretOnly := []PreviewVariableInput{{Name: "TEST_KEY", From: apphost.PreviewFromOwn, Kind: apphost.KindSecret}}
	if _, err := bed.service.SetAppPreviewVariables(ctx, testProject, testApp, secretOnly); !errors.As(err, &input) {
		t.Fatalf("a new secret with no value: err = %v", err)
	}
	withValue := []PreviewVariableInput{{Name: "TEST_KEY", From: apphost.PreviewFromOwn, Kind: apphost.KindSecret, Value: text("one")}}
	if _, err := bed.service.SetAppPreviewVariables(ctx, testProject, testApp, withValue); err != nil {
		t.Fatal(err)
	}
	if _, err := bed.service.SetAppPreviewVariables(ctx, testProject, testApp, secretOnly); err != nil {
		t.Fatalf("keeping a stored secret: %v", err)
	}
	if got := vault.values[apphost.AppPreviewSecretRef(testProject, testApp, "TEST_KEY").Path]; got != "one" {
		t.Fatalf("the kept secret was changed to %q", got)
	}
}

func TestSetAppPreviewVariables_ARemovedSecretLeavesTheVault(t *testing.T) {
	bed, vault := variablesBed(t)
	ctx := context.Background()
	if _, err := bed.service.SetAppPreviewVariables(ctx, testProject, testApp, []PreviewVariableInput{
		{Name: "TEST_KEY", From: apphost.PreviewFromOwn, Kind: apphost.KindSecret, Value: text("one")}}); err != nil {
		t.Fatal(err)
	}
	if _, err := bed.service.SetAppPreviewVariables(ctx, testProject, testApp, nil); err != nil {
		t.Fatal(err)
	}
	if len(vault.values) != 0 {
		t.Fatalf("a secret that is no longer in the set stayed in the vault: %v", vault.values)
	}
}

func TestSetAppPreviewVariables_AFailedVaultWriteSavesNothing(t *testing.T) {
	bed, vault := variablesBed(t)
	vault.putErr = errors.New("vault down")
	ctx := context.Background()
	_, err := bed.service.SetAppPreviewVariables(ctx, testProject, testApp, []PreviewVariableInput{
		{Name: "LOG_LEVEL", From: apphost.PreviewFromApp},
		{Name: "TEST_KEY", From: apphost.PreviewFromOwn, Kind: apphost.KindSecret, Value: text("s")}})
	if err == nil {
		t.Fatal("the failure was swallowed")
	}
	read, _ := bed.service.AppPreviewSettings(ctx, testProject, testApp)
	if len(read.Variables) != 0 {
		t.Fatalf("a half-written set was saved: %+v", read.Variables)
	}
}

func TestSetAppPreviewVariables_RefusesWhatThePreviewMayNotHave(t *testing.T) {
	bed, _ := variablesBed(t)
	ctx := context.Background()
	var input *InputError
	for name, vars := range map[string][]PreviewVariableInput{
		"the production database":   {{Name: "DATABASE_URL", From: apphost.PreviewFromApp}},
		"a variable the app lacks":  {{Name: "NOPE", From: apphost.PreviewFromApp}},
		"a bad name":                {{Name: "1x", From: apphost.PreviewFromOwn, Kind: apphost.KindLiteral, Value: text("v")}},
		"a literal with no value":   {{Name: "X", From: apphost.PreviewFromOwn, Kind: apphost.KindLiteral}},
		"a duplicate":               {{Name: "LOG_LEVEL", From: apphost.PreviewFromApp}, {Name: "LOG_LEVEL", From: apphost.PreviewFromApp}},
		"a reference of its own":    {{Name: "X", From: apphost.PreviewFromOwn, Kind: apphost.KindReference}},
		"a shared one with a value": {{Name: "LOG_LEVEL", From: apphost.PreviewFromApp, Value: text("x")}},
	} {
		if _, err := bed.service.SetAppPreviewVariables(ctx, testProject, testApp, vars); !errors.As(err, &input) {
			t.Errorf("%s: err = %v, want an InputError", name, err)
		}
	}
}

func TestSetAppPreviewVariables_ModeAndAccessSurviveAndSurviveIt(t *testing.T) {
	bed, _ := variablesBed(t)
	ctx := context.Background()
	if _, err := bed.service.SetAppPreviewVariables(ctx, testProject, testApp, []PreviewVariableInput{{Name: "LOG_LEVEL", From: apphost.PreviewFromApp}}); err != nil {
		t.Fatal(err)
	}
	if _, err := bed.service.SetAppPreviewMode(ctx, testProject, testApp, PreviewModePullRequests); err != nil {
		t.Fatal(err)
	}
	if _, err := bed.service.SetAppPreviewAccess(ctx, testProject, testApp, PreviewAccess{PublicLinks: true}); err != nil {
		t.Fatal(err)
	}
	got, err := bed.service.AppPreviewSettings(ctx, testProject, testApp)
	if err != nil || len(got.Variables) != 1 || got.Mode != PreviewModePullRequests || !got.PublicLinks {
		t.Fatalf("one save undid another: %+v %v", got, err)
	}
	if _, err := bed.service.SetAppPreviewVariables(ctx, testProject, testApp, nil); err != nil {
		t.Fatal(err)
	}
	got, _ = bed.service.AppPreviewSettings(ctx, testProject, testApp)
	if got.Mode != PreviewModePullRequests || !got.PublicLinks || len(got.Variables) != 0 {
		t.Fatalf("saving variables undid the mode or access: %+v", got)
	}
}

func TestSetAppPreviewVariables_NotConnectedAndNoVault(t *testing.T) {
	ctx := context.Background()
	bare := newTestBed(true)
	bare.service.EnableApps(AppSupport{Apps: envApps{}, Limits: fakeLimits{}, Files: bare.provider, PreviewSecrets: &memoryPreviewVault{values: map[string]string{}}})
	if _, err := bare.service.SetAppPreviewVariables(ctx, testProject, testApp, nil); !errors.Is(err, ErrNotConnected) {
		t.Errorf("no repository: err = %v", err)
	}
	novault, _ := variablesBed(t)
	novault.service.apps.PreviewSecrets = nil
	var input *InputError
	_, err := novault.service.SetAppPreviewVariables(ctx, testProject, testApp, []PreviewVariableInput{
		{Name: "K", From: apphost.PreviewFromOwn, Kind: apphost.KindSecret, Value: text("v")}})
	if !errors.As(err, &input) {
		t.Errorf("a secret with no vault: err = %v, want an InputError", err)
	}
}

func TestSetAppPreviewVariables_ASecretValueHasASize(t *testing.T) {
	bed, _ := variablesBed(t)
	ctx := context.Background()
	var input *InputError
	for name, value := range map[string]string{"empty": "", "huge": string(make([]byte, MaxPreviewSecretBytes+1))} {
		_, err := bed.service.SetAppPreviewVariables(ctx, testProject, testApp, []PreviewVariableInput{
			{Name: "K", From: apphost.PreviewFromOwn, Kind: apphost.KindSecret, Value: &value}})
		if !errors.As(err, &input) {
			t.Errorf("%s: err = %v, want an InputError", name, err)
		}
	}
}

func TestSetAppPreviewVariables_OnlyAnOwnSecretLeavesTheVaultWhenItGoes(t *testing.T) {
	bed, vault := variablesBed(t)
	ctx := context.Background()
	if _, err := bed.service.SetAppPreviewVariables(ctx, testProject, testApp, []PreviewVariableInput{
		{Name: "LOG_LEVEL", From: apphost.PreviewFromApp},
		{Name: "MODE", From: apphost.PreviewFromOwn, Kind: apphost.KindLiteral, Value: text("x")}}); err != nil {
		t.Fatal(err)
	}
	if _, err := bed.service.SetAppPreviewVariables(ctx, testProject, testApp, nil); err != nil {
		t.Fatal(err)
	}
	if len(vault.deleted) != 0 {
		t.Fatalf("a literal or shared variable led to vault deletes: %v", vault.deleted)
	}
}

func TestSetAppPreviewVariables_RefusesAValueThatNamesASharedVariable(t *testing.T) {
	bed, vault := variablesBed(t)
	for name, input := range map[string]PreviewVariableInput{
		"literal": {Name: "DB", From: apphost.PreviewFromOwn, Kind: apphost.KindLiteral, Value: text("p=${{ shared.DB_PASS }}")},
		"secret":  {Name: "KEY", From: apphost.PreviewFromOwn, Kind: apphost.KindSecret, Value: text("${{shared.STRIPE_KEY}}")},
	} {
		_, err := bed.service.SetAppPreviewVariables(context.Background(), testProject, testApp, []PreviewVariableInput{input})
		var invalid *InputError
		if !errors.As(err, &invalid) {
			t.Errorf("%s: err = %v, want an input error", name, err)
		}
	}
	if len(vault.values) != 0 {
		t.Errorf("a refused set left values in the vault: %v", vault.values)
	}
}

func TestSetAppPreviewVariables_RefusesAReservedNameAndKeepsNothing(t *testing.T) {
	bed, vault := variablesBed(t)
	var input *InputError
	_, err := bed.service.SetAppPreviewVariables(context.Background(), testProject, testApp, []PreviewVariableInput{
		{Name: "LD_PRELOAD", From: apphost.PreviewFromOwn, Kind: apphost.KindSecret, Value: text("/tmp/x.so")},
	})
	if !errors.As(err, &input) || !strings.Contains(input.Reason, "LD_PRELOAD") {
		t.Fatalf("err = %v, want an input refusal naming the variable", err)
	}
	if len(vault.values) != 0 {
		t.Fatalf("vault = %v, want nothing written", vault.values)
	}
}
