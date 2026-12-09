package apppreviews

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// EXC-660: a preview of an app whose Admin let previews read the database gets a login of its own, and loses it when
// the setting goes off.

type fakeDatabase struct {
	granted, revoked []string
	grantErr         error
	revokeErr        error
	read             bool
	settingErr       error
}

func (f *fakeDatabase) Supported(context.Context, string) error { return nil }

func (f *fakeDatabase) Grant(_ context.Context, _, previewID string) (string, error) {
	if f.grantErr != nil {
		return "", f.grantErr
	}
	f.granted = append(f.granted, previewID)
	return "postgresql://login-of-" + previewID + ":pw@db:5432/app?sslmode=require", nil
}

func (f *fakeDatabase) Revoke(_ context.Context, _, previewID string) error {
	f.revoked = append(f.revoked, previewID)
	return f.revokeErr
}

func (f *fakeDatabase) PreviewDatabaseRead(context.Context, string, string) (bool, error) {
	return f.read, f.settingErr
}

func databaseSyncer(vars []apphost.PreviewVariable, database *fakeDatabase) (*EnvSyncer, *fakeEnvVault, *fakeEnvApps) {
	syncer, vault, apps := newSyncer(vars)
	return syncer.WithDatabase(database, database), vault, apps
}

var previewDatabaseSecret = apphost.AppSecretRef("proj-1", "pv-abc", apphost.PreviewDatabaseEnvName)

func TestEnvSync_DatabaseOffGivesNoLoginAndTouchesNoDatabase(t *testing.T) {
	database := &fakeDatabase{}
	syncer, vault, apps := databaseSyncer(nil, database)
	if err := syncer.Sync(context.Background(), envParent(), envPreview()); err != nil {
		t.Fatal(err)
	}
	if len(database.granted)+len(database.revoked) != 0 || len(apps.updated) != 0 || len(vault.data[previewDatabaseSecret.Path]) != 0 {
		t.Fatalf("granted %v, revoked %v, updates %d", database.granted, database.revoked, len(apps.updated))
	}
}

func TestEnvSync_DatabaseOnGivesThePreviewItsOwnLoginAsASecret(t *testing.T) {
	database := &fakeDatabase{read: true}
	syncer, vault, apps := databaseSyncer(nil, database)
	if err := syncer.Sync(context.Background(), envParent(), envPreview()); err != nil {
		t.Fatal(err)
	}
	if len(database.granted) != 1 || database.granted[0] != "abc" {
		t.Fatalf("granted %v: the login is made for the preview's own id", database.granted)
	}
	if len(apps.updated) != 1 || !apps.updated[0].PreviewDatabase {
		t.Fatalf("updates %+v", apps.updated)
	}
	var found *apphost.EnvVar
	for i, variable := range apps.updated[0].Env {
		if variable.Name == apphost.PreviewDatabaseEnvName {
			found = &apps.updated[0].Env[i]
		}
	}
	if found == nil || found.Kind != apphost.KindSecret || found.Secret == nil || *found.Secret != previewDatabaseSecret {
		t.Fatalf("the variable %+v: the URL holds a password, so it is a secret at the preview's own path", found)
	}
	if got := vault.data[previewDatabaseSecret.Path][apphost.AppSecretValueKey]; got != "postgresql://login-of-abc:pw@db:5432/app?sslmode=require" {
		t.Fatalf("the vault holds %q", got)
	}
}

func TestEnvSync_AFailedLoginStopsTheDeployAndWritesNothing(t *testing.T) {
	database := &fakeDatabase{read: true, grantErr: errors.New("the database is down")}
	syncer, vault, apps := databaseSyncer(nil, database)
	if err := syncer.Sync(context.Background(), envParent(), envPreview()); err == nil {
		t.Fatal("a preview was deployed without the login it was promised")
	}
	if len(apps.updated) != 0 || len(vault.data[previewDatabaseSecret.Path]) != 0 {
		t.Fatalf("updates %d, vault %v", len(apps.updated), vault.data[previewDatabaseSecret.Path])
	}
}

func TestEnvSync_AnUnreadableSettingStopsTheDeploy(t *testing.T) {
	database := &fakeDatabase{settingErr: errors.New("store down")}
	syncer, _, apps := databaseSyncer(nil, database)
	if err := syncer.Sync(context.Background(), envParent(), envPreview()); err == nil || len(apps.updated) != 0 || len(database.granted) != 0 {
		t.Fatalf("err = %v", err)
	}
}

func TestEnvSync_ANamedDatabaseUrlClashesWithTheLoginAndNothingIsMade(t *testing.T) {
	database := &fakeDatabase{read: true}
	own := "x"
	syncer, _, apps := databaseSyncer([]apphost.PreviewVariable{{Name: apphost.PreviewDatabaseEnvName, From: apphost.PreviewFromOwn, Kind: apphost.KindLiteral, Value: &own}}, database)
	err := syncer.Sync(context.Background(), envParent(), envPreview())
	if !errors.Is(err, ErrDatabaseVariableClash) || len(database.granted) != 0 || len(apps.updated) != 0 {
		t.Fatalf("err = %v, granted %v", err, database.granted)
	}
}

func TestEnvSync_TurningTheSettingOffTakesTheLoginBack(t *testing.T) {
	database := &fakeDatabase{}
	syncer, vault, apps := databaseSyncer(nil, database)
	preview := envPreview()
	preview.PreviewDatabase = true
	preview.Env = []apphost.EnvVar{{Name: apphost.PreviewDatabaseEnvName, Kind: apphost.KindSecret, Secret: &previewDatabaseSecret}}
	vault.data[previewDatabaseSecret.Path] = map[string]string{apphost.AppSecretValueKey: "postgresql://old"}
	if err := syncer.Sync(context.Background(), envParent(), preview); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(database.revoked) != "[abc]" {
		t.Fatalf("revoked %v", database.revoked)
	}
	if len(apps.updated) != 1 || apps.updated[0].PreviewDatabase || len(apps.updated[0].Env) != 0 {
		t.Fatalf("updates %+v", apps.updated)
	}
	if _, kept := vault.data[previewDatabaseSecret.Path]; kept {
		t.Fatal("the URL stayed in the preview's vault")
	}
}

func TestEnvSync_TheDatabaseBeingDownDoesNotKeepALoginBackFromGoing(t *testing.T) {
	database := &fakeDatabase{revokeErr: ErrDatabaseUnreachable}
	syncer, _, apps := databaseSyncer(nil, database)
	preview := envPreview()
	preview.PreviewDatabase = true
	if err := syncer.Sync(context.Background(), envParent(), preview); err != nil || len(apps.updated) != 1 {
		t.Fatalf("err = %v, updates %d", err, len(apps.updated))
	}
	database = &fakeDatabase{revokeErr: errors.New("boom")}
	syncer, _, apps = databaseSyncer(nil, database)
	if err := syncer.Sync(context.Background(), envParent(), preview); err == nil || len(apps.updated) != 0 {
		t.Fatalf("a login that could not be dropped was said to be gone: %v", err)
	}
}

func TestEnvSync_ForgetDatabaseDropsTheLoginTheVariableAndTheFlag(t *testing.T) {
	database := &fakeDatabase{read: true}
	syncer, vault, apps := databaseSyncer(nil, database)
	preview := envPreview()
	preview.PreviewDatabase = true
	preview.Env = []apphost.EnvVar{{Name: apphost.PreviewDatabaseEnvName, Kind: apphost.KindSecret, Secret: &previewDatabaseSecret}}
	vault.data[previewDatabaseSecret.Path] = map[string]string{apphost.AppSecretValueKey: "postgresql://old"}
	if err := syncer.ForgetDatabase(context.Background(), preview); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(database.revoked) != "[abc]" || len(apps.updated) != 1 || apps.updated[0].PreviewDatabase || len(apps.updated[0].Env) != 0 {
		t.Fatalf("revoked %v, updates %+v", database.revoked, apps.updated)
	}
	if _, kept := vault.data[previewDatabaseSecret.Path]; kept {
		t.Fatal("the URL stayed in the vault")
	}
}

func TestEnvSync_ForgetDatabaseOfAPreviewThatNeverHadOneDoesNothing(t *testing.T) {
	database := &fakeDatabase{}
	syncer, _, apps := databaseSyncer(nil, database)
	if err := syncer.ForgetDatabase(context.Background(), envPreview()); err != nil || len(apps.updated) != 0 || len(database.revoked) != 0 {
		t.Fatalf("err = %v, revoked %v", err, database.revoked)
	}
}
