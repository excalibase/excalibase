package handler

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// A suspension made on another replica never reaches this replica's guard
// cache, so /info must read the standing afresh: the auth service and engine
// act on a 200 from it.
func TestInfoReadsSuspensionPastTheGuardCache(t *testing.T) {
	instances, guard, suspend := cachedGuardOverProjectP1()
	_ = instances
	h := &ProvisioningHandler{}
	h.SetServingGuard(guard)

	refused := func() bool {
		w := httptest.NewRecorder()
		return h.refuseSuspendedProject(w, httptest.NewRequest(http.MethodGet, "/info", nil), "p1")
	}
	if refused() {
		t.Fatal("a good-standing project was refused")
	}
	suspend()
	if !refused() {
		t.Fatal("/info served a project whose owner another replica suspended: the check trusted the cache")
	}
}

// cachedGuardOverProjectP1 is a guard that trusts what it read for an hour, as
// a replica does for another replica's suspension, and the call that suspends
// p1's owner behind its back.
func cachedGuardOverProjectP1() (storage.InstanceStore, *orgguard.Guard, func()) {
	instances := fakestore.NewInstances()
	instances.Items["p1"] = &domain.DatabaseInstance{ProjectID: "p1", OrgID: "o1", OwnerID: "u1", Status: "ACTIVE"}
	var suspended atomic.Pointer[map[string]bool]
	suspended.Store(&map[string]bool{})
	guard := orgguard.New(instances, func(context.Context) (map[string]bool, error) {
		return maps.Clone(*suspended.Load()), nil
	}).WithServingTTL(time.Hour)
	return instances, guard, func() { suspended.Store(&map[string]bool{"o1": true}) }
}

func TestSecretOfAProjectSuspendedElsewhereIsRefused(t *testing.T) {
	instances, guard, suspend := cachedGuardOverProjectP1()
	h := &VaultHandler{instances: instances, servingGuard: guard}
	refused := func() bool {
		w := httptest.NewRecorder()
		return h.refuseSecretOfUnservableProject(context.Background(), w, "projects/p1/credentials/excalibase_app")
	}
	if refused() {
		t.Fatal("a good-standing project's credentials were refused")
	}
	suspend()
	if !refused() {
		t.Fatal("credentials handed out for a project another replica suspended: the check trusted the cache")
	}
}

func TestFunctionRuntimeReplayOfAProjectSuspendedElsewhereIsRefused(t *testing.T) {
	_, guard, suspend := cachedGuardOverProjectP1()
	h := &FunctionHandler{orgGuard: guard}
	if err := guard.CheckServing(context.Background(), "p1"); err != nil { // the replica has served it
		t.Fatal(err)
	}
	suspend()
	if _, err := h.ReplayRuntimeFor(context.Background(), "p1"); !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Fatalf("runtime for a project another replica suspended: %v, want ErrOrgSuspended", err)
	}
}

func TestFunctionDeployReplayOfAProjectSuspendedElsewhereIsRefused(t *testing.T) {
	_, guard, suspend := cachedGuardOverProjectP1()
	h := &FunctionHandler{orgGuard: guard}
	if err := guard.CheckServing(context.Background(), "p1"); err != nil {
		t.Fatal(err)
	}
	suspend()
	defer func() {
		if recover() != nil {
			t.Fatal("replay went past the suspension check: it trusted the cache")
		}
	}()
	if _, err := h.ReplayDeploys(context.Background(), "p1"); !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Fatalf("replay of a project another replica suspended: %v, want ErrOrgSuspended", err)
	}
}
