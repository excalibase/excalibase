package sitebuilds

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/features"
)

// EXC-660: an Admin lets an app's previews read the project's database; off until they do.

type fakeDatabaseControl struct {
	unsupported error
	withdrawErr error
	withdrawn   []string
}

func (f *fakeDatabaseControl) DatabaseSupported(context.Context, string) error { return f.unsupported }

func (f *fakeDatabaseControl) WithdrawDatabaseAccess(_ context.Context, _, appID string) error {
	f.withdrawn = append(f.withdrawn, appID)
	return f.withdrawErr
}

func databaseBed(t *testing.T, control *fakeDatabaseControl) *testBed {
	t.Helper()
	bed := newTestBed(true)
	bed.service.EnableApps(AppSupport{Apps: envApps{}, Limits: fakeLimits{}, Files: bed.provider, PreviewDatabase: control,
		Flags: features.NewStatic(features.AppGitBuilds, features.AppPreviews)})
	bed.connectApp(AppSettings{})
	return bed
}

func TestPreviewDatabase_IsOffUntilAnAdminTurnsItOn(t *testing.T) {
	bed := databaseBed(t, &fakeDatabaseControl{})
	settings, err := bed.service.AppPreviewSettings(context.Background(), testProject, testApp)
	if err != nil || settings.DatabaseRead {
		t.Fatalf("settings %+v, err %v", settings, err)
	}
}

func TestSetAppPreviewDatabase_TurnsItOnAndOffAndTheOffTakesTheLoginsBack(t *testing.T) {
	control := &fakeDatabaseControl{}
	bed := databaseBed(t, control)
	ctx := context.Background()
	settings, err := bed.service.SetAppPreviewDatabase(ctx, testProject, testApp, true)
	if err != nil || !settings.DatabaseRead {
		t.Fatalf("on: %+v %v", settings, err)
	}
	if len(control.withdrawn) != 0 {
		t.Fatalf("turning it on withdrew logins: %v", control.withdrawn)
	}
	settings, err = bed.service.SetAppPreviewDatabase(ctx, testProject, testApp, false)
	if err != nil || settings.DatabaseRead {
		t.Fatalf("off: %+v %v", settings, err)
	}
	if len(control.withdrawn) != 1 || control.withdrawn[0] != testApp {
		t.Fatalf("withdrawn %v", control.withdrawn)
	}
}

func TestSetAppPreviewDatabase_RefusesADatabaseThatCannotGiveALogin(t *testing.T) {
	control := &fakeDatabaseControl{unsupported: &apppreviews.DatabaseRefusal{Reason: "previews can read a Postgres database only for now"}}
	bed := databaseBed(t, control)
	var input *InputError
	_, err := bed.service.SetAppPreviewDatabase(context.Background(), testProject, testApp, true)
	if !errors.As(err, &input) || input.Reason != control.unsupported.Error() {
		t.Fatalf("err = %v: the reason must reach the person", err)
	}
	settings, _ := bed.service.AppPreviewSettings(context.Background(), testProject, testApp)
	if settings.DatabaseRead {
		t.Fatal("the setting was saved after the refusal")
	}
}

func TestSetAppPreviewDatabase_AnInstallWithNoDatabaseControlRefusesIt(t *testing.T) {
	bed := newTestBed(true)
	bed.service.EnableApps(AppSupport{Apps: envApps{}, Limits: fakeLimits{}, Files: bed.provider,
		Flags: features.NewStatic(features.AppGitBuilds, features.AppPreviews)})
	bed.connectApp(AppSettings{})
	var input *InputError
	if _, err := bed.service.SetAppPreviewDatabase(context.Background(), testProject, testApp, true); !errors.As(err, &input) {
		t.Fatalf("err = %v", err)
	}
}

func TestSetAppPreviewDatabase_ANamedDatabaseUrlVariableIsRefusedWhileItIsOn(t *testing.T) {
	bed, _ := variablesBed(t)
	bed.service.apps.PreviewDatabase = &fakeDatabaseControl{}
	own := "x"
	if _, err := bed.service.SetAppPreviewVariables(context.Background(), testProject, testApp, []PreviewVariableInput{
		{Name: apphost.PreviewDatabaseEnvName, From: apphost.PreviewFromOwn, Kind: apphost.KindLiteral, Value: &own}}); err != nil {
		t.Fatal(err)
	}
	var input *InputError
	if _, err := bed.service.SetAppPreviewDatabase(context.Background(), testProject, testApp, true); !errors.As(err, &input) {
		t.Fatalf("err = %v: the login would replace the Admin's variable", err)
	}
}

func TestSetAppPreviewDatabase_AFailedWithdrawalIsToldButTheSettingIsSaved(t *testing.T) {
	control := &fakeDatabaseControl{withdrawErr: errors.New("database down")}
	bed := databaseBed(t, control)
	ctx := context.Background()
	if _, err := bed.service.SetAppPreviewDatabase(ctx, testProject, testApp, true); err != nil {
		t.Fatal(err)
	}
	if _, err := bed.service.SetAppPreviewDatabase(ctx, testProject, testApp, false); err == nil {
		t.Fatal("a login that could not be taken back was said to be gone")
	}
	settings, _ := bed.service.AppPreviewSettings(ctx, testProject, testApp)
	if settings.DatabaseRead {
		t.Fatal("the setting stayed on: new previews would get a login")
	}
}

func TestSetAppPreviewDatabase_PreviewsOfAppsAreBehindTheFlagAndTheConnection(t *testing.T) {
	bed := newTestBed(true)
	bed.service.EnableApps(AppSupport{Apps: envApps{}, Limits: fakeLimits{}, Files: bed.provider, PreviewDatabase: &fakeDatabaseControl{},
		Flags: features.NewStatic(features.AppGitBuilds)})
	bed.connectApp(AppSettings{})
	if _, err := bed.service.SetAppPreviewDatabase(context.Background(), testProject, testApp, true); !errors.Is(err, ErrAppPreviewsOff) {
		t.Fatalf("err = %v", err)
	}
}

func TestPreviewDatabaseRead_AnswersTheSettingForTheEnvSync(t *testing.T) {
	bed := databaseBed(t, &fakeDatabaseControl{})
	reader := NewPreviewVariables(bed.store)
	if on, err := reader.PreviewDatabaseRead(context.Background(), testProject, testApp); err != nil || on {
		t.Fatalf("on = %v, err = %v", on, err)
	}
	if _, err := bed.service.SetAppPreviewDatabase(context.Background(), testProject, testApp, true); err != nil {
		t.Fatal(err)
	}
	if on, err := reader.PreviewDatabaseRead(context.Background(), testProject, testApp); err != nil || !on {
		t.Fatalf("on = %v, err = %v", on, err)
	}
	if on, _ := reader.PreviewDatabaseRead(context.Background(), testProject, "app-gone"); on {
		t.Fatal("an app with no connection reads the database")
	}
}
