package service

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
)

const (
	blockedBefore = "203.0.113.7"
	blockedLater  = "203.0.113.8"
)

// portChange is a change that writes the public Services again, and the addresses an open port carries after it.
type portChange struct {
	run    func(context.Context, *testing.T, *standingHarness) error
	ranges []string
	deny   bool
}

var portChanges = map[string]portChange{
	"the access list": {func(ctx context.Context, t *testing.T, h *standingHarness) error {
		_, err := h.isolation.endpoints.SetAllowedSources(ctx, h.inst.ProjectID, mustAllowList(t, false, "198.51.100.0/24"))
		return err
	}, []string{"198.51.100.0/24"}, false},
	"a block": {func(ctx context.Context, t *testing.T, h *standingHarness) error {
		_, err := h.isolation.endpoints.AddBan(ctx, h.inst.ProjectID, testBan(t, h.inst.ProjectID, blockedLater, 2))
		return err
	}, []string{blockedBefore + "/32", blockedLater + "/32"}, true},
	"a block taken back": {func(ctx context.Context, _ *testing.T, h *standingHarness) error {
		_, err := h.isolation.endpoints.RemoveBan(ctx, h.inst.ProjectID, blockedBefore+"/32")
		return err
	}, nil, false},
	"a move": {func(ctx context.Context, _ *testing.T, h *standingHarness) error {
		_, err := h.isolation.Isolate(ctx, h.inst.ProjectID)
		return err
	}, []string{blockedBefore + "/32"}, true},
}

// newBlockedHarness is an open port with one blocked address.
func newBlockedHarness(t *testing.T, dbType domain.DatabaseType) *standingHarness {
	t.Helper()
	h := newStandingHarness(t, dbType)
	svc := h.isolation.endpoints
	svc.UseSourceAllowList(newFakeAllowListStore(), allowListFlags(true))
	guardOn(svc, true, "cilium")
	if _, err := svc.AddBan(context.Background(), h.inst.ProjectID, testBan(t, h.inst.ProjectID, blockedBefore, 2)); err != nil {
		t.Fatal(err)
	}
	return h
}

// carries fails unless every public Service of the project is there, the read address too, with exactly these addresses.
func (h *standingHarness) carries(t *testing.T, ranges []string, deny bool) {
	t.Helper()
	want := 2 // the database's own and its read address
	if h.inst.DBType == domain.MySQL {
		want = 1
	}
	if len(h.kube.PublicDBServices) != want {
		t.Errorf("%d public Services, want %d", len(h.kube.PublicDBServices), want)
	}
	for name, spec := range h.kube.PublicDBServices {
		if !slices.Equal(spec.SourceRanges, ranges) || spec.DenySourceRanges != deny {
			t.Errorf("%s carries %v, deny %v; want %v, deny %v", name, spec.SourceRanges, spec.DenySourceRanges, ranges, deny)
		}
	}
}

// EXC-1491: the organisation's owner is suspended in the middle of a change while the project's maker is in good
// standing: no port stays open, the read port included, and the release opens both.
func TestAChangeThatMeetsTheSuspensionLeavesNoPortOpen(t *testing.T) {
	for _, dbType := range []domain.DatabaseType{domain.PostgreSQL, domain.MySQL} {
		for name, change := range portChanges {
			t.Run(string(dbType)+" "+name, func(t *testing.T) {
				h := newBlockedHarness(t, dbType)
				h.kube.during = func() { h.stop(t) }
				if err := change.run(context.Background(), t, h); err != nil && !errors.Is(err, orgguard.ErrOrgSuspended) {
					t.Errorf("the change: %v", err)
				}
				h.closed(t, "after the change")
				h.release(t)
			})
		}
	}
}

// The mirror: the project's maker is suspended and the organisation's owner is in good standing. That suspension closes
// no port and no release would open one, so each way that writes the port leaves it open and does what was asked.
func TestAPortWhoseMakerIsSuspendedStaysOpen(t *testing.T) {
	for _, dbType := range []domain.DatabaseType{domain.PostgreSQL, domain.MySQL} {
		for name, change := range portChanges {
			t.Run(string(dbType)+" "+name, func(t *testing.T) {
				h := newBlockedHarness(t, dbType)
				h.makerGone = true
				if err := change.run(context.Background(), t, h); err != nil {
					t.Errorf("the change: %v", err)
				}
				h.carries(t, change.ranges, change.deny)
			})
		}
	}
}

func TestTheOtherWaysToAPortWhoseMakerIsSuspended(t *testing.T) {
	t.Run("the owner's suspension and release", func(t *testing.T) {
		h := newBlockedHarness(t, domain.PostgreSQL)
		h.makerGone = true
		h.stop(t)
		h.closed(t, "after the suspension")
		h.release(t)
		h.carries(t, []string{blockedBefore + "/32"}, true)
	})
	t.Run("the sweep of lapsed blocks", func(t *testing.T) {
		h := newBlockedHarness(t, domain.PostgreSQL)
		h.makerGone = true
		h.isolation.endpoints.now = func() time.Time { return banTestNow.Add(3 * time.Hour) }
		if err := h.isolation.endpoints.SweepExpiredBans(context.Background()); err != nil {
			t.Errorf("the sweep: %v", err)
		}
		h.carries(t, nil, false)
	})
	t.Run("opening both ports", func(t *testing.T) {
		h := newStandingHarness(t, domain.PostgreSQL)
		h.makerGone = true
		reader := h.reader(t)
		for _, open := range []bool{false, true} {
			if _, err := reader.SetPublic(context.Background(), h.inst.ProjectID, open); err != nil {
				t.Errorf("the public port, open %v: %v", open, err)
			}
		}
		if _, err := reader.SetReadAddress(context.Background(), h.inst.ProjectID, true); err != nil {
			t.Errorf("the read port: %v", err)
		}
		h.carries(t, nil, false)
	})
}

func (h *standingHarness) reader(t *testing.T) *DBReadAddressService {
	t.Helper()
	reader, ok := h.republish.(*DBReadAddressService)
	if !ok {
		t.Fatal("the project has no read address")
	}
	return reader
}
