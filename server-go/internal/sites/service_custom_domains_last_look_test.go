package sites_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/sites"
)

// A domain whose time is over is looked at once more: in order, it goes live; if nobody can tell, it stays for the next pass;
// if another project has proven the name meanwhile, it goes.
func TestADomainIsLookedAtOnceMoreBeforeItIsDropped(t *testing.T) {
	for name, tc := range map[string]struct {
		proven    bool
		meanwhile func(t *testing.T, h *domainHarness, claim *sites.CustomHostname)
		want      sites.SweepReport
		left      int
	}{
		"in order": {true, func(_ *testing.T, h *domainHarness, _ *sites.CustomHostname) {
			h.zone.SetState("www.example.com", "active", "active")
		}, sites.SweepReport{Activated: 1}, 1},
		"nobody can tell": {true, func(_ *testing.T, h *domainHarness, _ *sites.CustomHostname) {
			h.zone.FailGet = errors.New("down")
		}, sites.SweepReport{Failed: 1}, 1},
		"proven by another project": {false, func(t *testing.T, h *domainHarness, claim *sites.CustomHostname) {
			h.add(t, h.otherSite(t, otherProject, "owner"), "www.example.com")
			h.prove(t, claim)
			*h.clock = h.clock.Add(time.Second)
		}, sites.SweepReport{Expired: 1}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			h := newDomainHarness(t)
			site := h.liveSite(t, "shop")
			claim := h.claim(t, site, "www.example.com")
			if tc.proven {
				h.prove(t, claim)
				h.refresh(t, site, claim.ID)
			}
			*h.clock = h.clock.Add(sites.PendingHostnameLifetime + time.Hour)
			tc.meanwhile(t, h, claim)
			if got := h.service.RefreshPendingHostnames(context.Background()); got != tc.want {
				t.Errorf("report = %+v, want %+v", got, tc.want)
			}
			if listed, err := h.hostnames.ListProjectHostnames(context.Background(), testProject); err != nil || len(listed) != tc.left {
				t.Errorf("left = %+v, %v, want %d", listed, err, tc.left)
			}
		})
	}
}
