package domain

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"
)

var banClock = time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

func manualBan(t *testing.T, cidr string, hours int) DBEndpointBan {
	t.Helper()
	ban, err := NewManualDBBan("proj-a", cidr, hours, "scanner", "user-1", banClock)
	if err != nil {
		t.Fatalf("NewManualDBBan(%q, %d): %v", cidr, hours, err)
	}
	return ban
}

func TestNewManualDBBanCanonicalisesAndSetsExpiry(t *testing.T) {
	ban := manualBan(t, " 203.0.113.7 ", 24)
	if ban.CIDR != "203.0.113.7/32" || ban.Reason != DBBanReasonManual || ban.Origin != DBBanOriginAdmin {
		t.Fatalf("got %+v", ban)
	}
	if want := banClock.Add(24 * time.Hour); !ban.ExpiresAt.Equal(want) || !ban.CreatedAt.Equal(banClock) {
		t.Fatalf("expiry %v, created %v", ban.ExpiresAt, ban.CreatedAt)
	}
	if ban.CreatedBy != "user-1" || ban.Note != "scanner" || ban.ProjectID != "proj-a" {
		t.Fatalf("got %+v", ban)
	}
}

func TestNewManualDBBanAcceptsTheEdgesOfTheRules(t *testing.T) {
	for name, tc := range map[string]struct {
		cidr  string
		hours int
	}{
		"one hour":        {"203.0.113.7", 1},
		"thirty days":     {"203.0.113.7", 720},
		"widest IPv4":     {"198.51.0.0/16", 2},
		"widest IPv6":     {"2001:db8::/32", 2},
		"single IPv6":     {"2001:db8::1", 2},
		"narrow IPv4 net": {"198.51.100.0/24", 2},
	} {
		if _, err := NewManualDBBan("p", tc.cidr, tc.hours, "", "u", banClock); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestNewManualDBBanRefuses(t *testing.T) {
	long := strings.Repeat("a", MaxDBBanNote+1)
	for name, tc := range map[string]struct {
		cidr  string
		hours int
		note  string
	}{
		"not an address":      {"nope", 2, ""},
		"empty":               {"", 2, ""},
		"every address":       {"0.0.0.0/0", 2, ""},
		"wider than /16":      {"10.0.0.0/15", 2, ""},
		"IPv6 wider than /32": {"2001::/31", 2, ""},
		"host bits set":       {"198.51.100.7/24", 2, ""},
		"loopback":            {"127.0.0.1", 2, ""},
		"link local":          {"169.254.1.1", 2, ""},
		"multicast":           {"224.0.0.1", 2, ""},
		"unspecified":         {"0.0.0.0", 2, ""},
		"IPv4 in IPv6":        {"::ffff:203.0.113.7", 2, ""},
		"zoned":               {"fe80::1%eth0", 2, ""},
		"under an hour":       {"203.0.113.7", 0, ""},
		"negative":            {"203.0.113.7", -1, ""},
		"over thirty days":    {"203.0.113.7", 721, ""},
		"note too long":       {"203.0.113.7", 2, long},
		"note with a newline": {"203.0.113.7", 2, "a\nb"},
	} {
		_, err := NewManualDBBan("p", tc.cidr, tc.hours, tc.note, "u", banClock)
		if !errors.Is(err, ErrInvalidDBBan) {
			t.Errorf("%s: want ErrInvalidDBBan, got %v", name, err)
		}
	}
}

func TestNewManualDBBanNeedsAnActor(t *testing.T) {
	if _, err := NewManualDBBan("p", "203.0.113.7", 2, "", "", banClock); !errors.Is(err, ErrInvalidDBBan) {
		t.Fatalf("want ErrInvalidDBBan, got %v", err)
	}
}

func TestActiveDBBansDropsExpiredAndSorts(t *testing.T) {
	older := manualBan(t, "203.0.113.9", 2)
	newer := manualBan(t, "198.51.100.1", 2)
	expired := manualBan(t, "192.0.2.5", 2)
	expired.ExpiresAt = banClock
	got := ActiveDBBans([]DBEndpointBan{older, expired, newer}, banClock)
	if len(got) != 2 || got[0].CIDR != "198.51.100.1/32" || got[1].CIDR != "203.0.113.9/32" {
		t.Fatalf("got %+v", got)
	}
}

func TestDBBanRenderingFollowsTheAllowListRule(t *testing.T) {
	bans := []DBEndpointBan{manualBan(t, "203.0.113.9", 2), manualBan(t, "198.51.100.0/24", 2)}
	tests := map[string]struct {
		access DBSourceAccess
		bans   []DBEndpointBan
		ranges []string
		mode   DBBanMode
	}{
		"any with bans":    {DBSourceAccessAny, bans, []string{"198.51.100.0/24", "203.0.113.9/32"}, DBBanModeEnforced},
		"unset with bans":  {DBSourceAccessUnset, bans, []string{"198.51.100.0/24", "203.0.113.9/32"}, DBBanModeEnforced},
		"any with no bans": {DBSourceAccessAny, nil, nil, DBBanModeEnforced},
		"listed wins":      {DBSourceAccessListed, bans, nil, DBBanModeStored},
		"listed with none": {DBSourceAccessListed, nil, nil, DBBanModeStored},
		"host only":        {DBSourceAccessHost, bans, nil, DBBanModeHostOnly},
	}
	for name, tc := range tests {
		ranges, mode := DBBanRendering(tc.access, tc.bans)
		if !slices.Equal(ranges, tc.ranges) || mode != tc.mode {
			t.Errorf("%s: got %v %q, want %v %q", name, ranges, mode, tc.ranges, tc.mode)
		}
	}
}

func fillBans(t *testing.T, count int, origin DBBanOrigin) []DBEndpointBan {
	t.Helper()
	bans := make([]DBEndpointBan, 0, count)
	for i := 0; i < count; i++ {
		ban := manualBan(t, "198.51.100.1", 2)
		ban.CIDR = fmt.Sprintf("10.1.%d.%d/32", i/250, i%250+1)
		ban.Origin = origin
		ban.CreatedAt = banClock.Add(time.Duration(i) * time.Minute)
		bans = append(bans, ban)
	}
	return bans
}

func TestDBBanRoomBelowTheCapNeedsNoEviction(t *testing.T) {
	evict, err := DBBanRoom(fillBans(t, MaxActiveDBBans-1, DBBanOriginAdmin), "203.0.113.7/32")
	if err != nil || evict != "" {
		t.Fatalf("got %q, %v", evict, err)
	}
}

func TestDBBanRoomAtTheCapRefusesWhenAllAreManual(t *testing.T) {
	_, err := DBBanRoom(fillBans(t, MaxActiveDBBans, DBBanOriginAdmin), "203.0.113.7/32")
	if !errors.Is(err, ErrDBBanLimit) {
		t.Fatalf("want ErrDBBanLimit, got %v", err)
	}
}

func TestDBBanRoomAtTheCapDropsTheOldestAutomaticBan(t *testing.T) {
	bans := fillBans(t, MaxActiveDBBans, DBBanOriginAdmin)
	bans[5].Origin, bans[9].Origin = DBBanOriginAuto, DBBanOriginAuto
	evict, err := DBBanRoom(bans, "203.0.113.7/32")
	if err != nil || evict != bans[5].CIDR {
		t.Fatalf("got %q, %v; want %q", evict, err, bans[5].CIDR)
	}
}

func TestDBBanRoomReplacingAnExistingEntryNeedsNoRoom(t *testing.T) {
	bans := fillBans(t, MaxActiveDBBans, DBBanOriginAdmin)
	evict, err := DBBanRoom(bans, bans[3].CIDR)
	if err != nil || evict != "" {
		t.Fatalf("got %q, %v", evict, err)
	}
}

func TestNewManualDBBanRefusesEveryControlCharacterInTheNote(t *testing.T) {
	for _, note := range []string{"a\tb", "a\x00b", "a\x1bb", "a\u0085b", "a b"} {
		if _, err := NewManualDBBan("p", "203.0.113.7", 2, note, "u", banClock); !errors.Is(err, ErrInvalidDBBan) {
			t.Errorf("%q: want ErrInvalidDBBan, got %v", note, err)
		}
	}
}

// The limit counts characters, as the Studio field does, not bytes.
func TestABanNoteOfMultibyteCharactersWithinTheLimitIsAccepted(t *testing.T) {
	note := strings.Repeat("ế", MaxDBBanNote)
	if _, err := NewManualDBBan("p", "203.0.113.7", 2, note, "u", banClock); err != nil {
		t.Fatalf("%d characters refused: %v", MaxDBBanNote, err)
	}
	if _, err := NewManualDBBan("p", "203.0.113.7", 2, note+"ế", "u", banClock); !errors.Is(err, ErrInvalidDBBan) {
		t.Fatalf("one over the limit: %v", err)
	}
}

func TestNewAutoDBBan_IsOneAddressPlacedBySystemAndNeverForever(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct{ address, cidr string }{"v4": {"203.0.113.9", "203.0.113.9/32"}, "v6": {"2001:db8::9", "2001:db8::9/128"}} {
		ban, err := NewAutoDBBan("p1", netip.MustParseAddr(tc.address), DBBanReasonFailedLogins, 24, "21 failed logins in 5m", now)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if ban.CIDR != tc.cidr || ban.Origin != DBBanOriginAuto || ban.Reason != DBBanReasonFailedLogins || ban.CreatedBy != DBBanAutoActor ||
			ban.ProjectID != "p1" || !ban.ExpiresAt.Equal(now.Add(24*time.Hour)) || !ban.CreatedAt.Equal(now) {
			t.Errorf("%s: ban = %+v", name, ban)
		}
	}
}

func TestNewAutoDBBan_RefusesWhatNoBanMayTouch(t *testing.T) {
	now := time.Now()
	ok := netip.MustParseAddr("203.0.113.9")
	for name, tc := range map[string]struct {
		address netip.Addr
		reason  DBBanReason
		hours   int
		note    string
	}{
		"loopback":         {netip.MustParseAddr("127.0.0.1"), DBBanReasonFailedLogins, 1, ""},
		"v4 in v6":         {netip.MustParseAddr("::ffff:203.0.113.9"), DBBanReasonFailedLogins, 1, ""},
		"invalid":          {netip.Addr{}, DBBanReasonFailedLogins, 1, ""},
		"manual reason":    {ok, DBBanReasonManual, 1, ""},
		"unknown reason":   {ok, DBBanReason("because"), 1, ""},
		"zero hours":       {ok, DBBanReasonConnectionFlood, 0, ""},
		"forever":          {ok, DBBanReasonConnectionFlood, MaxDBBanHours + 1, ""},
		"note with a line": {ok, DBBanReasonConnectionFlood, 1, "a\nb"},
	} {
		if _, err := NewAutoDBBan("p1", tc.address, tc.reason, tc.hours, tc.note, now); !errors.Is(err, ErrInvalidDBBan) {
			t.Errorf("%s: err = %v, want ErrInvalidDBBan", name, err)
		}
	}
}
