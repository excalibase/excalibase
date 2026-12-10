package apppreviews

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// EXC-660: a preview of an app whose Admin let previews read the database gets a login of its own, and loses it when
// the setting goes off.

type fakeDatabase struct {
	mu               sync.Mutex // removing every preview of a project runs the removals concurrently
	granted, revoked []string
	grantErr         error
	revokeErr        error
	read             bool
	readSeq          []bool
	settingErr       error
	onRevoke         func()
}

func (f *fakeDatabase) Supported(context.Context, string) error { return nil }

func (f *fakeDatabase) Grant(_ context.Context, _, previewID string) (string, error) {
	if f.grantErr != nil {
		return "", f.grantErr
	}
	f.mu.Lock()
	f.granted = append(f.granted, previewID)
	f.mu.Unlock()
	return "postgresql://login-of-" + previewID + ":pw@db:5432/app?sslmode=require", nil
}

func (f *fakeDatabase) Revoke(_ context.Context, _, previewID string) error {
	f.mu.Lock()
	f.revoked = append(f.revoked, previewID)
	f.mu.Unlock()
	if f.onRevoke != nil {
		f.onRevoke()
	}
	return f.revokeErr
}

func (f *fakeDatabase) PreviewDatabaseRead(context.Context, string, string) (bool, error) {
	if len(f.readSeq) > 0 {
		next := f.readSeq[0]
		f.readSeq = f.readSeq[1:]
		return next, f.settingErr
	}
	return f.read, f.settingErr
}

type fakeNetwork struct {
	mu        sync.Mutex
	withdrawn []string
	err       error
}

func (f *fakeNetwork) WithdrawPreviewDatabase(_ context.Context, _ string, preview *apphost.App) error {
	f.mu.Lock()
	f.withdrawn = append(f.withdrawn, preview.ID)
	f.mu.Unlock()
	return f.err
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

func TestEnvSync_ADatabaseThatIsDownNeverReportsALoginAsGone(t *testing.T) {
	for name, revokeErr := range map[string]error{"down": ErrDatabaseUnreachable, "failed": errors.New("boom")} {
		syncer, _, apps := databaseSyncer(nil, &fakeDatabase{revokeErr: revokeErr})
		preview := envPreview()
		preview.PreviewDatabase = true
		if err := syncer.Sync(context.Background(), envParent(), preview); err == nil || len(apps.updated) != 0 {
			t.Fatalf("%s: a login that could not be dropped was said to be gone: %v", name, err)
		}
		if err := syncer.ForgetDatabase(context.Background(), preview); err == nil || len(apps.updated) != 0 {
			t.Fatalf("%s: forget cleared a login that stayed: %v", name, err)
		}
	}
}

// The setting went off between the read and the grant: the login is taken back and the preview gets none.
func TestEnvSync_ASettingTurnedOffDuringTheDeployTakesTheNewLoginBack(t *testing.T) {
	database := &fakeDatabase{readSeq: []bool{true, false}}
	syncer, vault, apps := databaseSyncer(nil, database)
	if err := syncer.Sync(context.Background(), envParent(), envPreview()); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(database.granted) != "[abc]" || fmt.Sprint(database.revoked) != "[abc]" {
		t.Fatalf("granted %v, revoked %v", database.granted, database.revoked)
	}
	for _, update := range apps.updated {
		if update.PreviewDatabase {
			t.Fatalf("the preview was marked as reading the database: %+v", update)
		}
	}
	if _, kept := vault.data[previewDatabaseSecret.Path]; kept {
		t.Fatal("the URL stayed in the vault")
	}
}

// The preview was removed between the read and the grant: nothing may keep the login the grant made.
func TestEnvSync_APreviewRemovedDuringTheDeployTakesTheNewLoginBack(t *testing.T) {
	database := &fakeDatabase{read: true}
	syncer, _, apps := databaseSyncer(nil, database)
	apps.gone = true
	if err := syncer.Sync(context.Background(), envParent(), envPreview()); err == nil {
		t.Fatal("a deploy of a removed preview went on")
	}
	if fmt.Sprint(database.revoked) != "[abc]" || len(apps.updated) != 0 {
		t.Fatalf("revoked %v, updates %d", database.revoked, len(apps.updated))
	}
}

// The setting went off after the record was saved: the saved record is cleaned at once.
func TestEnvSync_ASettingTurnedOffAfterTheSaveIsForgotten(t *testing.T) {
	database := &fakeDatabase{readSeq: []bool{true, true, false}}
	syncer, _, apps := databaseSyncer(nil, database)
	if err := syncer.Sync(context.Background(), envParent(), envPreview()); err != nil {
		t.Fatal(err)
	}
	last := apps.updated[len(apps.updated)-1]
	if last.PreviewDatabase || fmt.Sprint(database.revoked) != "[abc]" {
		t.Fatalf("last update %+v, revoked %v", last, database.revoked)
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

// The login is dropped and the preview's reach with it: the running preview is taken off the database's network now.
func TestEnvSync_ForgetDatabaseTakesTheRunningPreviewOffTheNetworkToo(t *testing.T) {
	database, network := &fakeDatabase{}, &fakeNetwork{}
	syncer, _, apps := databaseSyncer(nil, database)
	syncer.WithNetwork(network)
	preview := envPreview()
	preview.PreviewDatabase = true
	if err := syncer.ForgetDatabase(context.Background(), preview); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(network.withdrawn) != "[pv-abc]" || len(apps.updated) != 1 || apps.updated[0].PreviewDatabase {
		t.Fatalf("withdrawn %v, updates %+v", network.withdrawn, apps.updated)
	}
}

func TestEnvSync_ANetworkThatCannotBeWithdrawnKeepsTheFlagForARetry(t *testing.T) {
	syncer, _, apps := databaseSyncer(nil, &fakeDatabase{})
	syncer.WithNetwork(&fakeNetwork{err: errors.New("engine down")})
	preview := envPreview()
	preview.PreviewDatabase = true
	if err := syncer.ForgetDatabase(context.Background(), preview); err == nil || len(apps.updated) != 0 {
		t.Fatalf("err = %v, updates %d: a reach that stayed was recorded as gone", err, len(apps.updated))
	}
}

// The network goes first and whatever the database does: a database that is down must not leave the reach open.
func TestEnvSync_ForgetDatabaseWithTheDatabaseDownStillTakesTheNetworkAndKeepsTheFlag(t *testing.T) {
	network := &fakeNetwork{}
	syncer, _, apps := databaseSyncer(nil, &fakeDatabase{revokeErr: ErrDatabaseUnreachable})
	syncer.WithNetwork(network)
	preview := envPreview()
	preview.PreviewDatabase = true
	if err := syncer.ForgetDatabase(context.Background(), preview); !errors.Is(err, ErrDatabaseUnreachable) {
		t.Fatalf("err = %v", err)
	}
	if fmt.Sprint(network.withdrawn) != "[pv-abc]" || len(apps.updated) != 0 {
		t.Fatalf("withdrawn %v, updates %d: the flag must stay so the sweep retries the login", network.withdrawn, len(apps.updated))
	}
}

func TestEnvSync_ForgetDatabaseWithTheNetworkDownStillDropsTheLogin(t *testing.T) {
	database := &fakeDatabase{}
	syncer, _, apps := databaseSyncer(nil, database)
	syncer.WithNetwork(&fakeNetwork{err: errors.New("engine down")})
	preview := envPreview()
	preview.PreviewDatabase = true
	if err := syncer.ForgetDatabase(context.Background(), preview); err == nil || fmt.Sprint(database.revoked) != "[abc]" || len(apps.updated) != 0 {
		t.Fatalf("err = %v, revoked %v, updates %d", err, database.revoked, len(apps.updated))
	}
}
