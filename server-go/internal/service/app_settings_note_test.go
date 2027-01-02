package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/appregistry"
)

const (
	shopOne  = "ghcr.io/acme/storefront:1"
	shopTwo  = "ghcr.io/acme/storefront:2"
	shopMain = "ghcr.io/acme/storefront:main"
)

var shopOld, shopNew = "sha256:" + strings.Repeat("ab", 32), "sha256:" + strings.Repeat("cd", 32)

// shopHistory is an app that deployed first, then second, through the deploy service.
type shopHistory struct {
	*servingFixture
	first string
}

func (f *shopHistory) push(t *testing.T, image, digest string) string {
	t.Helper()
	f.svc.SetImageResolver(&stubResolver{digest: digest})
	deploy, err := f.svc.DeployImage(context.Background(), f.app.ProjectID, f.app.ID, image, apphost.DeployOrigin{Actor: "ci"})
	if err != nil {
		t.Fatal(err)
	}
	return deploy.ID
}

func newShopHistory(t *testing.T, first, second, digest string) *shopHistory {
	t.Helper()
	f := &shopHistory{servingFixture: newServingFixture(t)}
	f.setStatus(apphost.StatusRunning)
	f.first = f.push(t, first, shopOld)
	f.push(t, second, digest)
	return f
}

func (f *shopHistory) rollBack(t *testing.T) *apphost.Deploy {
	t.Helper()
	deploy, err := f.svc.RedeployAppAs(context.Background(), f.app.ProjectID, f.app.ID, f.first, apphost.DeployOrigin{Actor: "dev-1"})
	if err != nil {
		t.Fatal(err)
	}
	return deploy
}

// read is the note a page finds later: in the list, and on the deploy asked for by itself.
func (f *shopHistory) read(t *testing.T) string {
	t.Helper()
	list, err := f.svc.ListDeploys(f.app.ProjectID, f.app.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	one, err := f.svc.GetDeploy(f.app.ProjectID, f.app.ID, list[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if one.SettingsNote != list[0].SettingsNote {
		t.Errorf("the list says %q, the deploy %q", list[0].SettingsNote, one.SettingsNote)
	}
	return list[0].SettingsNote
}

func (f *shopHistory) wantNote(t *testing.T, when, want string) {
	t.Helper()
	if got := f.read(t); got != want {
		t.Errorf("%s: %q", when, got)
	}
}

func (f *shopHistory) runs(t *testing.T, digest string) {
	t.Helper()
	if got := f.live(t).Spec.Template.Spec.Containers[0].Image; !strings.HasSuffix(got, "@"+digest) {
		t.Errorf("runs %s, want %s", got, digest)
	}
}

const stayOnOld = " To stay on this version, set the image to ghcr.io/acme/storefront@"

func TestRollBack_SaysWhatTheNextDeployRunsAlsoAfterAReload(t *testing.T) {
	for name, tt := range map[string]struct{ first, second, digest, want string }{
		"another tag": {shopOne, shopTwo, shopNew,
			"The app's settings are unchanged and still name " + shopTwo + ", so the next deploy runs that image again." + stayOnOld + shopOld + " before the next deploy."},
		"the same tag, pushed again": {shopMain, shopMain, shopNew,
			"The app's settings are unchanged and still name " + shopMain + ", so the next deploy runs what that name holds then, not this version." + stayOnOld + shopOld + " before the next deploy."},
		"the same version, only run again": {shopMain, shopMain, shopOld, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := newShopHistory(t, tt.first, tt.second, tt.digest)
			f.wantNote(t, "before the roll back", "")
			if got := f.rollBack(t).SettingsNote; got != tt.want {
				t.Errorf("the answer: %q", got)
			}
			f.runs(t, shopOld)
			f.wantNote(t, "read again", tt.want)
			f.svc.SetImageResolver(&stubResolver{digest: tt.digest})
			if _, err := f.svc.DeployCurrent(context.Background(), f.app.ProjectID, f.app.ID, apphost.DeployOrigin{Actor: "dev-1"}); err != nil {
				t.Fatal(err)
			}
			f.runs(t, tt.digest) // what the note said
			f.wantNote(t, "after the next deploy", "")
		})
	}
}

func (f *shopHistory) edit(t *testing.T, change func(*apphost.App)) {
	t.Helper()
	app, err := f.apps.Get(f.app.ProjectID, f.app.ID)
	if err != nil {
		t.Fatal(err)
	}
	change(app)
	if err := f.apps.Update(app, app.Version); err != nil {
		t.Fatal(err)
	}
}

func TestRollBack_DoingWhatTheNoteSaysKeepsTheVersion(t *testing.T) {
	f := newShopHistory(t, shopOne, shopTwo, shopNew)
	f.rollBack(t)
	for _, image := range []string{shopOne + "@" + shopOld, "ghcr.io/acme/storefront@" + shopOld} {
		f.edit(t, func(app *apphost.App) { app.Image, app.ResolvedDigest = image, "" })
		if got := f.read(t); got != "" {
			t.Errorf("the settings name this version as %s: %q", image, got)
		}
	}
	if _, err := f.svc.DeployCurrent(context.Background(), f.app.ProjectID, f.app.ID, apphost.DeployOrigin{Actor: "dev-1"}); err != nil {
		t.Fatal(err)
	}
	f.runs(t, shopOld)
}

func TestRollBack_SaysWhatAutoDeployGoesOnDoing(t *testing.T) {
	f := newShopHistory(t, shopOne, shopTwo, shopNew)
	f.edit(t, func(app *apphost.App) { app.AutoDeploy = true })
	f.rollBack(t)
	const want = " before the next deploy. Auto-deploy is on and still runs the next image that is pushed under the name in the settings. With a digest in the settings, auto-deploy has nothing to follow."
	if got := f.read(t); !strings.HasSuffix(got, want) {
		t.Errorf("%q", got)
	}
}

// An app built from git names no image a person could type: the note names none either.
func TestRollBack_AGitBuiltAppIsToldWithoutAnImageName(t *testing.T) {
	f := newShopHistory(t, shopOne, shopTwo, shopNew)
	f.rollBack(t)
	guard, err := appregistry.NewInternal("ghcr.io", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.internal = guard
	const want = "The app's settings are unchanged, so the next deploy runs the newest build again. To stay on this version, do not deploy before a corrected commit is built."
	if got := f.read(t); got != want {
		t.Errorf("%q", got)
	}
}

// A size change is recorded as a deploy too; it does not end what the note says.
func TestRollBack_TheNoteOutlivesASizeChange(t *testing.T) {
	again := &apphost.Deploy{ID: "b", Kind: apphost.DeployKindDeploy, RedeployOf: "a", Status: apphost.DeployStatusSucceeded, Image: shopOne}
	svc := &AppDeployService{}
	got := svc.withSettingsNote(&apphost.App{Image: shopTwo}, []*apphost.Deploy{{ID: "c", Kind: apphost.DeployKindResize}, again})
	if got[0].SettingsNote != "" || got[1].SettingsNote == "" || again.SettingsNote != "" {
		t.Errorf("%+v %+v, the record itself %q", got[0], got[1], again.SettingsNote)
	}
}

type deploysUnread struct{ apphost.DeployStore }

func (deploysUnread) ListByApp(string, string, int) ([]*apphost.Deploy, error) {
	return nil, errors.New("the database does not answer")
}

// What the note needs cannot be read: the roll back itself goes on, without a note.
func TestRollBack_AnUnreadHistoryNeverStopsIt(t *testing.T) {
	again := &apphost.Deploy{RedeployOf: "a", Status: apphost.DeployStatusSucceeded, Image: "ghcr.io/acme/storefront@" + shopOld, ImageRef: shopMain, Digest: shopOld}
	svc := &AppDeployService{deploys: deploysUnread{}}
	if got := svc.settingsNote(&apphost.App{Image: shopMain}, again); got != "" {
		t.Errorf("%q", got)
	}
}
