package s3keys

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/s3gateway/sigv4"
)

// fakeServing answers for the project's state; the zero value is a running project.
type fakeServing struct {
	mu  sync.Mutex
	err error
}

func (f *fakeServing) set(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

func (f *fakeServing) CheckServing(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

func servingHarness() (*harness, *fakeServing, *Key, string) {
	h := newHarness()
	state := &fakeServing{}
	h.svc.SetServing(state)
	request := readWrite()
	request.Delete = true
	secret, key, _ := h.svc.Create(context.Background(), request)
	return h, state, key, secret
}

func TestAccess_RefusesAProjectThatIsNotServing(t *testing.T) {
	for _, op := range []Operation{OpRead, OpWrite, OpDelete} {
		h, state, key, _ := servingHarness()
		state.set(ErrProjectNotServing)
		if _, _, err := h.svc.Access(context.Background(), key.AccessKeyID, "photos", op); !errors.Is(err, ErrProjectNotServing) {
			t.Fatalf("op %d: %v", op, err)
		}
	}
}

func TestAccess_ServingProjectPasses(t *testing.T) {
	h, _, key, _ := servingHarness()
	if _, _, err := h.svc.Access(context.Background(), key.AccessKeyID, "photos", OpWrite); err != nil {
		t.Fatal(err)
	}
}

func TestAccess_ProjectBackInServiceAfterCancelPasses(t *testing.T) {
	h, state, key, _ := servingHarness()
	state.set(ErrProjectNotServing)
	if _, _, err := h.svc.Access(context.Background(), key.AccessKeyID, "photos", OpWrite); !errors.Is(err, ErrProjectNotServing) {
		t.Fatalf("during the grace: %v", err)
	}
	state.set(nil)
	if _, _, err := h.svc.Access(context.Background(), key.AccessKeyID, "photos", OpWrite); err != nil {
		t.Fatalf("the key was revoked by a refusal: %v", err)
	}
}

func TestAccess_UnreadableProjectIsAnOutageAndRevokesNothing(t *testing.T) {
	h, state, key, _ := servingHarness()
	down := errors.New("platform database is down")
	state.set(down)
	_, _, err := h.svc.Access(context.Background(), key.AccessKeyID, "photos", OpRead)
	if !errors.Is(err, down) || errors.Is(err, ErrProjectNotServing) || errors.Is(err, ErrUnknownKey) {
		t.Fatalf("an outage must surface as itself, got %v", err)
	}
	state.set(nil)
	if _, _, err := h.svc.Access(context.Background(), key.AccessKeyID, "photos", OpRead); err != nil {
		t.Fatalf("the key must survive the outage: %v", err)
	}
}

func TestAccess_SuspendedOwnerMayReadButNotWriteOrDelete(t *testing.T) {
	h, state, key, _ := servingHarness()
	state.set(ErrOwnerSuspended)
	if _, _, err := h.svc.Access(context.Background(), key.AccessKeyID, "photos", OpRead); err != nil {
		t.Fatalf("a suspended owner's files stay readable: %v", err)
	}
	for _, op := range []Operation{OpWrite, OpDelete} {
		if _, _, err := h.svc.Access(context.Background(), key.AccessKeyID, "photos", op); !errors.Is(err, ErrProjectNotServing) {
			t.Fatalf("op %d: %v", op, err)
		}
	}
}

func TestAuthenticate_NotServingIsOnlyToldToTheHolderOfTheSecret(t *testing.T) {
	h, state, key, secret := servingHarness()
	state.set(ErrProjectNotServing)
	if _, _, err := h.svc.Authenticate(context.Background(), signedCheck(secret, key.AccessKeyID)); !errors.Is(err, ErrProjectNotServing) {
		t.Fatalf("a good signature: %v", err)
	}
	if _, _, err := h.svc.Authenticate(context.Background(), signedCheck("not-the-secret", key.AccessKeyID)); !errors.Is(err, sigv4.ErrDenied) {
		t.Fatalf("a bad signature must look like any unknown key, got %v", err)
	}
}

func TestAuthenticate_SuspendedOwnerStillAuthorizes(t *testing.T) {
	h, state, key, secret := servingHarness()
	state.set(ErrOwnerSuspended)
	if _, _, err := h.svc.Authenticate(context.Background(), signedCheck(secret, key.AccessKeyID)); err != nil {
		t.Fatalf("reads stay open, so the first call must pass: %v", err)
	}
}

func TestAuthenticate_UnreadableProjectIsAnOutage(t *testing.T) {
	h, state, key, secret := servingHarness()
	state.set(errors.New("platform database is down"))
	_, _, err := h.svc.Authenticate(context.Background(), signedCheck(secret, key.AccessKeyID))
	if err == nil || errors.Is(err, sigv4.ErrDenied) || errors.Is(err, ErrProjectNotServing) {
		t.Fatalf("got %v", err)
	}
}

// A project that exists but cannot be used (paused, pausing, resuming, failed) keeps its files readable and takes
// no change, the rule a suspended owner is held to (EXC-1106).
func TestAccess_ReadOnlyProjectMayReadButNotWriteOrDelete(t *testing.T) {
	h, state, key, _ := servingHarness()
	state.set(ErrProjectReadOnly)
	if _, _, err := h.svc.Access(context.Background(), key.AccessKeyID, "photos", OpRead); err != nil {
		t.Fatalf("the files of a project that cannot run stay readable: %v", err)
	}
	for _, op := range []Operation{OpWrite, OpDelete} {
		if _, _, err := h.svc.Access(context.Background(), key.AccessKeyID, "photos", op); !errors.Is(err, ErrProjectNotServing) {
			t.Fatalf("op %d must answer as a project that is not available: %v", op, err)
		}
	}
}

func TestAuthenticate_ReadOnlyProjectStillAuthorizes(t *testing.T) {
	h, state, key, secret := servingHarness()
	state.set(ErrProjectReadOnly)
	if _, _, err := h.svc.Authenticate(context.Background(), signedCheck(secret, key.AccessKeyID)); err != nil {
		t.Fatalf("reads stay open, so the first call must pass: %v", err)
	}
}
