package sshbastion

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

const loopbackBan = "127.0.0.1/32"

func denyPage(cursor string, snapshot bool, entries ...DenyEntry) DenyPage {
	return DenyPage{Cursor: cursor, Snapshot: snapshot, Entries: entries}
}

func withClock(clock *lockedClock) func(*Config) {
	return func(c *Config) { c.now = clock.now }
}

// A banned address is closed at accept: no handshake, no key lookup and no
// failed login reported for it.
func TestABannedAddressIsDroppedBeforeTheHandshake(t *testing.T) {
	clock := newLockedClock()
	h := startBastionWith(t, allowAll(), withLimits(withClock(clock)))
	h.deny.serve(denyPage("5", true, DenyEntry{CIDR: loopbackBan, ExpiresAt: clock.now().Add(time.Hour)}), nil)
	if err := h.server.pullDenyList(context.Background()); err != nil {
		t.Fatalf("pull: %v", err)
	}
	signer := newEd25519Signer(t)
	h.keys.register(t, signer.PublicKey(), "sshk_banned")
	if _, err := h.dial(t, h.clientConfig(ssh.PublicKeys(signer))); err == nil {
		t.Fatal("a banned address logged in")
	}
	if got := h.server.Stats().BannedConnections; got != 1 {
		t.Fatalf("banned connections = %d, want 1", got)
	}
	if h.keys.lookupCount() != 0 {
		t.Fatal("a banned address reached the key lookup")
	}
	h.server.flushEvents(context.Background())
	if failed := h.events.withOutcome(outcomeAuthFailed); len(failed) != 0 {
		t.Fatalf("a banned drop was reported as a failed login: %+v", failed)
	}
}

func TestABanThatHasExpiredNoLongerDrops(t *testing.T) {
	clock := newLockedClock()
	h := startBastionWith(t, allowAll(), withLimits(withClock(clock)))
	h.deny.serve(denyPage("5", true, DenyEntry{CIDR: loopbackBan, ExpiresAt: clock.now().Add(time.Minute)}), nil)
	if err := h.server.pullDenyList(context.Background()); err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Minute)
	h.login(t, newEd25519Signer(t), "sshk_after_expiry")
	if got := h.server.Stats().BannedConnections; got != 0 {
		t.Fatalf("banned connections = %d after the ban expired", got)
	}
}

func TestDeniedMatchesAnIPv6EntryOverItsWholeSlash64(t *testing.T) {
	clock := newLockedClock()
	s := newBareServer(t, withClock(clock))
	until := clock.now().Add(time.Hour)
	s.applyDenyPage(denyPage("9", true,
		DenyEntry{CIDR: "2001:db8:1:2::/64", ExpiresAt: until},
		DenyEntry{CIDR: "203.0.113.7/32", ExpiresAt: until},
		DenyEntry{CIDR: "198.51.100.0/24", ExpiresAt: until}))
	cases := map[string]bool{
		"2001:db8:1:2::99":    true,
		"2001:db8:1:2:ffff::": true,
		"2001:db8:1:3::1":     false,
		"203.0.113.7":         true,
		"::ffff:203.0.113.7":  true,
		"203.0.113.8":         false,
		"198.51.100.200":      true,
	}
	for raw, want := range cases {
		if got := s.denied(netip.MustParseAddr(raw)); got != want {
			t.Errorf("denied(%s) = %v, want %v", raw, got, want)
		}
	}
}

func TestAChangeWithAPastExpiryLiftsTheBan(t *testing.T) {
	clock := newLockedClock()
	s := newBareServer(t, withClock(clock))
	addr := netip.MustParseAddr("203.0.113.7")
	s.applyDenyPage(denyPage("9", true, DenyEntry{CIDR: "203.0.113.7/32", ExpiresAt: clock.now().Add(time.Hour)}))
	if !s.denied(addr) {
		t.Fatal("the snapshot's ban is not applied")
	}
	s.applyDenyPage(denyPage("10", false, DenyEntry{CIDR: "203.0.113.7/32", ExpiresAt: clock.now().Add(-time.Second)}))
	if s.denied(addr) {
		t.Fatal("a lifted ban still drops")
	}
}

func TestASnapshotReplacesTheWholeCopy(t *testing.T) {
	clock := newLockedClock()
	s := newBareServer(t, withClock(clock))
	until := clock.now().Add(time.Hour)
	s.applyDenyPage(denyPage("9", true, DenyEntry{CIDR: "203.0.113.7/32", ExpiresAt: until}))
	s.applyDenyPage(denyPage("12", true, DenyEntry{CIDR: "203.0.113.8/32", ExpiresAt: until}))
	if s.denied(netip.MustParseAddr("203.0.113.7")) {
		t.Fatal("an entry missing from the new snapshot still drops")
	}
	if !s.denied(netip.MustParseAddr("203.0.113.8")) {
		t.Fatal("the new snapshot's entry is not applied")
	}
}

func TestMalformedDenyEntriesAreSkippedAndTheRestApplied(t *testing.T) {
	clock := newLockedClock()
	s := newBareServer(t, withClock(clock))
	until := clock.now().Add(time.Hour)
	s.applyDenyPage(denyPage("9", true,
		DenyEntry{CIDR: "nonsense", ExpiresAt: until},
		DenyEntry{CIDR: "10.0.0.0/33", ExpiresAt: until},
		DenyEntry{CIDR: "203.0.113.7/32", ExpiresAt: until}))
	if !s.denied(netip.MustParseAddr("203.0.113.7")) {
		t.Fatal("a good entry beside malformed ones was not applied")
	}
	if got := s.Stats().MalformedDenyEntries; got != 2 {
		t.Fatalf("malformed entries = %d, want 2", got)
	}
}

// A skipped entry is logged with what it held, so a bad row can be found and
// fixed; its pull still moves the cursor on (review of PR 1002, item 1).
func TestAMalformedDenyEntryIsLoggedAndThePullMovesOn(t *testing.T) {
	clock := newLockedClock()
	var logs bytes.Buffer
	deny := &fakeDeny{}
	s := newBareServer(t, func(c *Config) {
		c.now = clock.now
		c.DenyList = deny
		c.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	})
	deny.serve(denyPage("9", true, DenyEntry{CIDR: "10.0.0.1/8", ExpiresAt: clock.now().Add(time.Hour)}), nil)
	if err := s.pullDenyList(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := logs.String(); !strings.Contains(got, "deny-list entry skipped") || !strings.Contains(got, "10.0.0.1/8") {
		t.Fatalf("logs = %q", got)
	}
	if s.nextDenyCursor() != "9" || s.Stats().FailedDenyPulls != 0 {
		t.Fatalf("cursor %q, failed pulls %d", s.nextDenyCursor(), s.Stats().FailedDenyPulls)
	}
}

// Each pull sends the last cursor; once the snapshot interval has passed, the
// next pull asks for a full snapshot, so a missed entry is bounded.
func TestPullsSendTheCursorAndForceASnapshotEveryInterval(t *testing.T) {
	clock := newLockedClock()
	deny := &fakeDeny{}
	s := newBareServer(t, func(c *Config) {
		c.now = clock.now
		c.DenyList = deny
		c.DenySnapshotInterval = 5 * time.Minute
	})
	ctx := context.Background()
	deny.serve(denyPage("5", true), nil)
	mustPull(t, s)
	deny.serve(denyPage("7", false), nil)
	mustPull(t, s)
	clock.advance(5*time.Minute - time.Second)
	mustPull(t, s)
	clock.advance(time.Second)
	if err := s.pullDenyList(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{"", "5", "7", ""}
	if got := deny.asked(); !slices.Equal(got, want) {
		t.Fatalf("pulls sent %q, want %q", got, want)
	}
}

func mustPull(t *testing.T, s *Server) {
	t.Helper()
	if err := s.pullDenyList(context.Background()); err != nil {
		t.Fatalf("pull: %v", err)
	}
}

func TestAFailedPullKeepsTheCopyAndIsCounted(t *testing.T) {
	clock := newLockedClock()
	deny := &fakeDeny{}
	s := newBareServer(t, func(c *Config) {
		c.now = clock.now
		c.DenyList = deny
	})
	deny.serve(denyPage("5", true, DenyEntry{CIDR: "203.0.113.7/32", ExpiresAt: clock.now().Add(time.Hour)}), nil)
	mustPull(t, s)
	deny.serve(DenyPage{}, errors.New("control plane down"))
	if err := s.pullDenyList(context.Background()); err == nil {
		t.Fatal("a failed pull reported success")
	}
	if !s.denied(netip.MustParseAddr("203.0.113.7")) {
		t.Fatal("a failed pull emptied the copy")
	}
	if got := s.Stats().FailedDenyPulls; got != 1 {
		t.Fatalf("failed pulls = %d, want 1", got)
	}
	deny.serve(denyPage("6", false), nil)
	mustPull(t, s)
	if got := deny.asked(); got[len(got)-1] != "5" {
		t.Fatalf("after a failed pull the cursor is %q, want the last good one", got[len(got)-1])
	}
}
