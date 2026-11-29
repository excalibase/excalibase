package handler

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// A suspension made on another replica never reaches this replica's guard
// cache, so /info must read the standing afresh: the auth service and engine
// act on a 200 from it.
func TestInfoReadsSuspensionPastTheGuardCache(t *testing.T) {
	instances := fakestore.NewInstances()
	instances.Items["p1"] = &domain.DatabaseInstance{ProjectID: "p1", OrgID: "o1", OwnerID: "u1", Status: "ACTIVE"}
	var suspended atomic.Pointer[map[string]bool]
	suspended.Store(&map[string]bool{})
	guard := orgguard.New(instances, func(context.Context) (map[string]bool, error) {
		return maps.Clone(*suspended.Load()), nil
	}).WithServingTTL(time.Hour)
	h := &ProvisioningHandler{}
	h.SetServingGuard(guard)

	refused := func() bool {
		w := httptest.NewRecorder()
		return h.refuseSuspendedProject(w, httptest.NewRequest(http.MethodGet, "/info", nil), "p1")
	}
	if refused() {
		t.Fatal("a good-standing project was refused")
	}
	suspended.Store(&map[string]bool{"o1": true})
	if !refused() {
		t.Fatal("/info served a project whose owner another replica suspended: the check trusted the cache")
	}
}
