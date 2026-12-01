package apppreviews

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

const (
	testProject = "proj-abc"
	testApp     = "app-1"
	testDomain  = "apps.example.test"
)

type fakeStore struct {
	opened      *Preview
	maxProject  int
	maxInstall  int
	openErr     error
	openedCount int
}

func (f *fakeStore) Open(_ context.Context, preview *Preview, maxPerProject, maxInstall int) (*Preview, error) {
	f.openedCount++
	f.opened, f.maxProject, f.maxInstall = preview, maxPerProject, maxInstall
	return preview, f.openErr
}
func (f *fakeStore) Get(context.Context, string, string, string) (*Preview, error) { return nil, nil }
func (f *fakeStore) List(context.Context, string, string) ([]*Preview, error)      { return nil, nil }
func (f *fakeStore) Count(context.Context, string) (int, error)                    { return 0, nil }
func (f *fakeStore) MarkRemoving(context.Context, string, string) error            { return nil }
func (f *fakeStore) Delete(context.Context, string, string) error                  { return nil }

type fakeApps struct{ name string }

func (f fakeApps) Get(projectID, id string) (*apphost.App, error) {
	if projectID != testProject || id != testApp {
		return nil, nil
	}
	return &apphost.App{ID: id, ProjectID: projectID, Name: f.name}, nil
}

type fakeLimits struct{ perProject int }

func (f fakeLimits) MaxAppPreviews(context.Context, string) (int, error) { return f.perProject, nil }

func newService(store *fakeStore, appName string, perProject int) *Service {
	return NewService(store, fakeApps{name: appName}, fakeLimits{perProject: perProject},
		Options{Domain: testDomain, MaxInstall: 50, Now: func() time.Time { return time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC) }})
}

func TestOpen_RefusesAForkBeforeTouchingTheStore(t *testing.T) {
	store := &fakeStore{}
	_, err := newService(store, "web", 1).Open(context.Background(), Request{ProjectID: testProject, AppID: testApp, Number: 7, CommitSHA: "abc", FromFork: true})
	if !errors.Is(err, ErrForkPreview) || store.openedCount != 0 {
		t.Fatalf("err = %v, store opened %d", err, store.openedCount)
	}
}

func TestOpen_ValidatesTheRequest(t *testing.T) {
	cases := map[string]Request{
		"no pull request number":     {ProjectID: testProject, AppID: testApp, Number: 0},
		"a negative number":          {ProjectID: testProject, AppID: testApp, Number: -3},
		"a commit that is no commit": {ProjectID: testProject, AppID: testApp, Number: 1, CommitSHA: strings.Repeat("a", 300)},
	}
	for name, request := range cases {
		var input *InputError
		if _, err := newService(&fakeStore{}, "web", 1).Open(context.Background(), request); !errors.As(err, &input) {
			t.Errorf("%s: err = %v, want an InputError", name, err)
		}
	}
}

func TestOpen_AnAppTheProjectDoesNotHoldIsNotFound(t *testing.T) {
	_, err := newService(&fakeStore{}, "web", 1).Open(context.Background(), Request{ProjectID: "proj-other", AppID: testApp, Number: 1})
	if !errors.Is(err, apphost.ErrAppNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestOpen_PassesThePlanCapAndTheInstallCapToTheStore(t *testing.T) {
	store := &fakeStore{}
	preview, err := newService(store, "web", 3).Open(context.Background(), Request{ProjectID: testProject, AppID: testApp, Number: 12, CommitSHA: "abc123", Actor: "u1"})
	if err != nil {
		t.Fatal(err)
	}
	if store.maxProject != 3 || store.maxInstall != 50 {
		t.Errorf("caps = %d and %d, want 3 and 50", store.maxProject, store.maxInstall)
	}
	if preview.Number != 12 || preview.Status != StatusBuilding || preview.CommitSHA != "abc123" || preview.CreatedBy != "u1" || preview.AppID != testApp {
		t.Errorf("preview %+v", preview)
	}
}

func TestOpen_APlanThatOffersNoPreviewsRefuses(t *testing.T) {
	store := &fakeStore{}
	_, err := newService(store, "web", 0).Open(context.Background(), Request{ProjectID: testProject, AppID: testApp, Number: 1})
	if !errors.Is(err, ErrLimitReached) || store.openedCount != 0 {
		t.Fatalf("err = %v, store opened %d", err, store.openedCount)
	}
}

// The link cannot be guessed and carries no more of the app's name than a label allows.
func TestOpen_HostnameIsUnguessableAndAValidLabel(t *testing.T) {
	long := strings.Repeat("a", 40)
	first, err := newService(&fakeStore{}, long, 1).Open(context.Background(), Request{ProjectID: testProject, AppID: testApp, Number: 1})
	if err != nil {
		t.Fatal(err)
	}
	second, _ := newService(&fakeStore{}, long, 1).Open(context.Background(), Request{ProjectID: testProject, AppID: testApp, Number: 1})
	label, domain, _ := strings.Cut(first.Hostname, ".")
	prefix, random, found := strings.Cut(label, "--")
	if !found || domain != testDomain || len(prefix) > 30 || len(random) != 26 || len(label) > 63 {
		t.Fatalf("hostname %q", first.Hostname)
	}
	if first.Hostname == second.Hostname {
		t.Error("two previews share a hostname")
	}
}

func TestOpen_PassesTheStoresRefusalOn(t *testing.T) {
	for _, refusal := range []error{ErrLimitReached, ErrInstallFull, ErrRemoving} {
		_, err := newService(&fakeStore{openErr: refusal}, "web", 1).Open(context.Background(), Request{ProjectID: testProject, AppID: testApp, Number: 1})
		if !errors.Is(err, refusal) {
			t.Errorf("err = %v, want %v", err, refusal)
		}
	}
}
