package apppreviews

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

type fakeVariables struct {
	vars []apphost.PreviewVariable
	err  error
}

func (f fakeVariables) PreviewVariables(context.Context, string, string) ([]apphost.PreviewVariable, error) {
	return f.vars, f.err
}

type fakeEnvVault struct {
	data     map[string]map[string]string
	putErr   error
	getErr   error
	deletes  []string
	getCalls []string
}

func (f *fakeEnvVault) Get(path string) (map[string]string, error) {
	f.getCalls = append(f.getCalls, path)
	if f.getErr != nil {
		return nil, f.getErr
	}
	return f.data[path], nil
}

func (f *fakeEnvVault) Put(path string, data map[string]string) error {
	if f.putErr != nil {
		return f.putErr
	}
	f.data[path] = data
	return nil
}

func (f *fakeEnvVault) Delete(path string) error {
	delete(f.data, path)
	f.deletes = append(f.deletes, path)
	return nil
}

type fakeEnvApps struct {
	updated []*apphost.App
	err     error
	gone    bool
}

func (f *fakeEnvApps) Get(_, id string) (*apphost.App, error) {
	if f.gone {
		return nil, nil
	}
	if n := len(f.updated); n > 0 {
		copied := *f.updated[n-1]
		return &copied, nil
	}
	preview := envPreview()
	preview.ID = id
	return preview, nil
}

func (f *fakeEnvApps) Update(app *apphost.App, _ int) error {
	if f.err != nil {
		return f.err
	}
	copied := *app
	f.updated = append(f.updated, &copied)
	return nil
}

func envParent() *apphost.App {
	level, secret := "info", apphost.AppSecretRef("proj-1", "app-1", "STRIPE_KEY")
	return &apphost.App{ID: "app-1", ProjectID: "proj-1", Name: "web", Env: []apphost.EnvVar{
		{Name: "LOG_LEVEL", Kind: apphost.KindLiteral, Value: &level},
		{Name: "STRIPE_KEY", Kind: apphost.KindSecret, Secret: &secret},
		{Name: "DATABASE_URL", Kind: apphost.KindReference, Reference: &apphost.ReferenceTarget{SourceKind: apphost.SourceDatabase, SourceName: "main", Variable: "DATABASE_URL"}},
	}}
}

func envPreview() *apphost.App {
	return &apphost.App{ID: "pv-abc", ProjectID: "proj-1", Name: "pv-aaaaaaaaaaaaaaaaaaaaaaaaaa", PreviewOf: "app-1", Env: []apphost.EnvVar{}, Version: 4}
}

func newSyncer(vars []apphost.PreviewVariable) (*EnvSyncer, *fakeEnvVault, *fakeEnvApps) {
	vault := &fakeEnvVault{data: map[string]map[string]string{
		apphost.AppSecretRef("proj-1", "app-1", "STRIPE_KEY").Path:      {"value": "sk_live"},
		apphost.AppPreviewSecretRef("proj-1", "app-1", "TEST_KEY").Path: {"value": "sk_test"},
	}}
	apps := &fakeEnvApps{}
	return NewEnvSyncer(fakeVariables{vars: vars}, vault, apps), vault, apps
}

func TestEnvSync_NothingNamedLeavesThePreviewWithNothing(t *testing.T) {
	syncer, vault, apps := newSyncer(nil)
	if err := syncer.Sync(context.Background(), envParent(), envPreview()); err != nil {
		t.Fatal(err)
	}
	if len(apps.updated) != 0 || len(vault.getCalls) != 0 {
		t.Fatalf("an empty set and an empty preview needed no write: updates %v, vault reads %v", apps.updated, vault.getCalls)
	}
}

func TestEnvSync_GivesThePreviewOnlyWhatIsNamedAndCopiesSecretsToItsOwnPath(t *testing.T) {
	syncer, vault, apps := newSyncer([]apphost.PreviewVariable{
		{Name: "LOG_LEVEL", From: apphost.PreviewFromApp},
		{Name: "STRIPE_KEY", From: apphost.PreviewFromApp},
		{Name: "TEST_KEY", From: apphost.PreviewFromOwn, Kind: apphost.KindSecret},
	})
	if err := syncer.Sync(context.Background(), envParent(), envPreview()); err != nil {
		t.Fatal(err)
	}
	if len(apps.updated) != 1 || len(apps.updated[0].Env) != 3 {
		t.Fatalf("updates %+v", apps.updated)
	}
	for _, variable := range apps.updated[0].Env {
		if variable.Name == "DATABASE_URL" {
			t.Fatal("an unnamed variable reached the preview")
		}
	}
	for name, want := range map[string]string{"STRIPE_KEY": "sk_live", "TEST_KEY": "sk_test"} {
		got := vault.data[apphost.AppSecretRef("proj-1", "pv-abc", name).Path]["value"]
		if got != want {
			t.Errorf("%s at the preview's own path = %q, want %q", name, got, want)
		}
	}
}

func TestEnvSync_AVaultFailureDeploysNothing(t *testing.T) {
	syncer, vault, apps := newSyncer([]apphost.PreviewVariable{{Name: "STRIPE_KEY", From: apphost.PreviewFromApp}})
	vault.getErr = errors.New("vault down")
	if err := syncer.Sync(context.Background(), envParent(), envPreview()); err == nil {
		t.Fatal("the failure was swallowed")
	}
	if len(apps.updated) != 0 {
		t.Fatal("the preview's env was written after a failed read")
	}
	syncer, vault, apps = newSyncer([]apphost.PreviewVariable{{Name: "STRIPE_KEY", From: apphost.PreviewFromApp}})
	vault.putErr = errors.New("vault down")
	if err := syncer.Sync(context.Background(), envParent(), envPreview()); err == nil || len(apps.updated) != 0 {
		t.Fatalf("a failed copy must stop the deploy: %v, updates %d", err, len(apps.updated))
	}
}

func TestEnvSync_ASecretWithNoValueNamesTheVariableNotTheValue(t *testing.T) {
	syncer, vault, apps := newSyncer([]apphost.PreviewVariable{{Name: "TEST_KEY", From: apphost.PreviewFromOwn, Kind: apphost.KindSecret}})
	delete(vault.data, apphost.AppPreviewSecretRef("proj-1", "app-1", "TEST_KEY").Path)
	err := syncer.Sync(context.Background(), envParent(), envPreview())
	if err == nil || !strings.Contains(err.Error(), "TEST_KEY") || len(apps.updated) != 0 {
		t.Fatalf("err = %v, updates %d", err, len(apps.updated))
	}
}

func TestEnvSync_AVariableTheAppLostStopsTheDeployWithItsName(t *testing.T) {
	syncer, _, apps := newSyncer([]apphost.PreviewVariable{{Name: "SENTRY_DSN", From: apphost.PreviewFromApp}})
	err := syncer.Sync(context.Background(), envParent(), envPreview())
	if !errors.Is(err, apphost.ErrPreviewParentVariableMissing) || !strings.Contains(err.Error(), "SENTRY_DSN") || len(apps.updated) != 0 {
		t.Fatalf("err = %v", err)
	}
	refused := newReference("DATABASE_URL")
	syncer, _, _ = newSyncer([]apphost.PreviewVariable{refused})
	if err := syncer.Sync(context.Background(), envParent(), envPreview()); !errors.Is(err, apphost.ErrPreviewVariableNotShareable) {
		t.Fatalf("a shared database reference: err = %v", err)
	}
}

func newReference(name string) apphost.PreviewVariable {
	return apphost.PreviewVariable{Name: name, From: apphost.PreviewFromApp}
}

func TestEnvSync_AStaleSecretLeavesThePreviewsVaultAndAnUnchangedEnvWritesNothing(t *testing.T) {
	syncer, vault, apps := newSyncer([]apphost.PreviewVariable{{Name: "LOG_LEVEL", From: apphost.PreviewFromApp}})
	preview := envPreview()
	old := apphost.AppSecretRef("proj-1", "pv-abc", "OLD_KEY")
	preview.Env = []apphost.EnvVar{{Name: "OLD_KEY", Kind: apphost.KindSecret, Secret: &old}}
	vault.data[old.Path] = map[string]string{"value": "old"}
	if err := syncer.Sync(context.Background(), envParent(), preview); err != nil {
		t.Fatal(err)
	}
	if _, kept := vault.data[old.Path]; kept {
		t.Fatal("a secret the set no longer names stayed in the preview's vault")
	}
	again := apps.updated[0]
	if err := syncer.Sync(context.Background(), envParent(), again); err != nil {
		t.Fatal(err)
	}
	if len(apps.updated) != 1 {
		t.Fatal("a second sync of the same set wrote the app again")
	}
}

func TestEnvSync_RefusesAnAppThatIsNotThisParentsPreview(t *testing.T) {
	syncer, _, apps := newSyncer([]apphost.PreviewVariable{{Name: "LOG_LEVEL", From: apphost.PreviewFromApp}})
	other := envPreview()
	other.PreviewOf = "app-2"
	if err := syncer.Sync(context.Background(), envParent(), other); err == nil {
		t.Fatal("a preview of another app was given this app's variables")
	}
	normal := envPreview()
	normal.PreviewOf = ""
	if err := syncer.Sync(context.Background(), envParent(), normal); err == nil {
		t.Fatal("an ordinary app was rewritten as a preview")
	}
	if len(apps.updated) != 0 {
		t.Fatal("wrote anyway")
	}
}

func TestEnvSync_TheEnvIsExactlyWhatWasBuilt(t *testing.T) {
	vars := []apphost.PreviewVariable{{Name: "LOG_LEVEL", From: apphost.PreviewFromApp}}
	syncer, _, apps := newSyncer(vars)
	if err := syncer.Sync(context.Background(), envParent(), envPreview()); err != nil {
		t.Fatal(err)
	}
	want, _ := apphost.PreviewEnv(envParent(), "pv-abc", vars)
	if !reflect.DeepEqual(apps.updated[0].Env, want.Env) {
		t.Fatalf("env %+v, want %+v", apps.updated[0].Env, want.Env)
	}
}

func TestEnvSync_AKeptSecretStaysAndAGoneLiteralIsNoError(t *testing.T) {
	syncer, vault, _ := newSyncer([]apphost.PreviewVariable{{Name: "STRIPE_KEY", From: apphost.PreviewFromApp}})
	preview := envPreview()
	kept := apphost.AppSecretRef("proj-1", "pv-abc", "STRIPE_KEY")
	gone := "x"
	preview.Env = []apphost.EnvVar{{Name: "STRIPE_KEY", Kind: apphost.KindSecret, Secret: &kept}, {Name: "OLD", Kind: apphost.KindLiteral, Value: &gone}}
	if err := syncer.Sync(context.Background(), envParent(), preview); err != nil {
		t.Fatal(err)
	}
	if vault.data[kept.Path]["value"] != "sk_live" {
		t.Fatal("a secret that stays in the set was deleted with the stale ones")
	}
	for _, path := range vault.deletes {
		if path == kept.Path {
			t.Fatal("deleted the kept secret")
		}
	}
}

func TestEnvSync_APreviewInAnotherProjectIsRefused(t *testing.T) {
	syncer, _, apps := newSyncer([]apphost.PreviewVariable{{Name: "LOG_LEVEL", From: apphost.PreviewFromApp}})
	foreign := envPreview()
	foreign.ProjectID = "proj-2"
	if err := syncer.Sync(context.Background(), envParent(), foreign); err == nil || len(apps.updated) != 0 {
		t.Fatalf("err = %v", err)
	}
}
