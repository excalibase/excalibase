package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// A project that is being restored gets a refusal it can retry, not a bare sentence.
func TestOpeningThePortDuringARestoreSaysToWaitForIt(t *testing.T) {
	h := newEndpointHarness(t, string(domain.StatusRestoring))
	if _, err := h.svc.SetPublic(context.Background(), endpointProject, true); !errors.Is(err, ErrPortWaitsForRestore) {
		t.Fatalf("want ErrPortWaitsForRestore, got %v", err)
	}
	if h.serviceExists(t) {
		t.Fatal("a refused open must publish nothing")
	}
}

// A project on its way out is not active: the caller is told so.
func TestOpeningThePortOfAProjectOnItsWayOutNeedsAnActiveProject(t *testing.T) {
	for _, status := range []string{string(domain.StatusDeleting), string(domain.StatusPendingDeletion), string(domain.StatusBackupsPendingDelete)} {
		h := newEndpointHarness(t, status)
		_, err := h.svc.SetPublic(context.Background(), endpointProject, true)
		if !errors.Is(err, ErrProjectNotActive) || err.Error() == "" {
			t.Fatalf("%s: want ErrProjectNotActive, got %v", status, err)
		}
		if h.serviceExists(t) {
			t.Fatalf("%s: a refused open must publish nothing", status)
		}
	}
}

// When the owner's standing cannot be read (its second question, the creator's account), a change is refused
// and the port that is already open stays open: a failed read is never a reason to cut customers off.
func TestAnUnreadableCreatorStandingRefusesTheChangeAndLeavesThePortOpen(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	h.withAllowList(true)
	ctx := context.Background()
	if _, err := h.svc.SetAllowedSources(ctx, endpointProject, mustAllowList(t, true)); err != nil {
		t.Fatalf("allow any: %v", err)
	}
	h.openPublic(t)

	instances := fakestore.NewInstances()
	instances.Create(&domain.DatabaseInstance{ProjectID: endpointProject, OrgID: "org-a", OwnerID: "user-a", Status: "ACTIVE"})
	guard := orgguard.New(instances, func(context.Context) (map[string]bool, error) { return map[string]bool{}, nil }).
		WithSuspendedUsers(func(context.Context) (map[string]bool, error) { return nil, errors.New("users list unreadable") })
	h.svc.SetOrgGuard(guard)

	if _, err := h.svc.SetPublic(ctx, endpointProject, true); !errors.Is(err, orgguard.ErrCheckUnavailable) {
		t.Fatalf("SetPublic: want ErrCheckUnavailable, got %v", err)
	}
	if _, err := h.svc.SetAllowedSources(ctx, endpointProject, mustAllowList(t, false, "198.51.100.7")); !errors.Is(err, orgguard.ErrCheckUnavailable) {
		t.Fatalf("SetAllowedSources: want ErrCheckUnavailable, got %v", err)
	}
	if !h.serviceExists(t) {
		t.Fatal("the open port was closed by a refused change")
	}
	if endpoint, _ := h.store.GetDatabaseEndpoint(ctx, endpointProject); !endpoint.IsPublic() || endpoint.Port == 0 {
		t.Fatalf("the port was given up: %+v", endpoint)
	}
	if ranges, _ := h.publicSpecRanges(t); ranges != nil {
		t.Fatalf("a refused list reached the Service: %v", ranges)
	}
}
