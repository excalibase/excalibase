package domain

import (
	"net/netip"
	"testing"
	"time"
)

func edgeRules() SSHEdgeBanRules {
	rules := DefaultSSHEdgeBanRules()
	rules.NeverBan = []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")}
	return rules
}

func TestDefaultSSHEdgeBanRulesAreTheApprovedNumbers(t *testing.T) {
	rules := DefaultSSHEdgeBanRules()
	want := SSHEdgeBanRules{Threshold: 10, Window: 5 * time.Minute, FirstBan: 15 * time.Minute, MaxBan: 24 * time.Hour,
		Keep: 14 * 24 * time.Hour, ExemptKeyAge: 7 * 24 * time.Hour, ExemptWithin: 24 * time.Hour, ExemptMultiplier: 10,
		GuardPercent: 25, GuardMinUsers: 3}
	if rules.Threshold != want.Threshold || rules.Window != want.Window || rules.FirstBan != want.FirstBan || rules.MaxBan != want.MaxBan ||
		rules.Keep != want.Keep || rules.ExemptKeyAge != want.ExemptKeyAge || rules.ExemptWithin != want.ExemptWithin ||
		rules.ExemptMultiplier != want.ExemptMultiplier || rules.GuardPercent != want.GuardPercent || rules.GuardMinUsers != want.GuardMinUsers {
		t.Fatalf("defaults = %+v, want %+v", rules, want)
	}
	if len(rules.NeverBan) != 0 {
		t.Fatalf("no address is spared by default beyond the internal ranges, got %v", rules.NeverBan)
	}
}

func TestSSHEdgeNetworkKeysIPv4ByAddressAndIPv6ByItsSlash64(t *testing.T) {
	cases := map[string]string{
		"203.0.113.7":                  "203.0.113.7/32",
		"::ffff:203.0.113.7":           "203.0.113.7/32",
		"2001:db8:1:2:aaaa::1":         "2001:db8:1:2::/64",
		"2001:db8:1:2:ffff:ffff:0:abc": "2001:db8:1:2::/64",
	}
	for raw, want := range cases {
		got, err := SSHEdgeNetwork(raw)
		if err != nil || got.String() != want {
			t.Errorf("SSHEdgeNetwork(%q) = %v, %v; want %s", raw, got, err, want)
		}
	}
	for _, bad := range []string{"", "not-an-ip", "203.0.113.0/24", "fe80::1%eth0"} {
		_, err := SSHEdgeNetwork(bad)
		if err == nil {
			t.Errorf("SSHEdgeNetwork(%q) should refuse", bad)
		}
	}
}

func judge(rules SSHEdgeBanRules, network string, facts SSHEdgeFacts) SSHEdgeSkip {
	return rules.Judge(netip.MustParsePrefix(network), facts)
}

func TestJudgeBansAtTheThresholdAndNotOneBelow(t *testing.T) {
	rules := edgeRules()
	if got := judge(rules, "203.0.113.7/32", SSHEdgeFacts{Failures: 9}); got != SSHEdgeSkipBelowThreshold {
		t.Fatalf("9 failures: %q, want below threshold", got)
	}
	if got := judge(rules, "203.0.113.7/32", SSHEdgeFacts{Failures: 10}); got != SSHEdgeBan {
		t.Fatalf("10 failures: %q, want a ban", got)
	}
}

func TestJudgeNeverBansTheOperatorsListOrOurOwnRanges(t *testing.T) {
	rules := edgeRules()
	for _, network := range []string{"198.51.100.9/32", "10.42.0.7/32", "172.16.3.4/32", "192.168.1.1/32", "100.64.0.1/32", "fd00:1:2:3::/64", "127.0.0.1/32"} {
		got := judge(rules, network, SSHEdgeFacts{Failures: 1000})
		if got != SSHEdgeSkipNeverBan {
			t.Errorf("%s with 1000 failures: %q, want never-ban", network, got)
		}
	}
}

func TestJudgeExemptsAQualifyingLoginUntilTenTimesTheThreshold(t *testing.T) {
	rules := edgeRules()
	exempt := SSHEdgeFacts{Failures: 100, AgedUsers: 1, ActiveUsers: 100}
	if got := judge(rules, "203.0.113.7/32", exempt); got != SSHEdgeSkipExempt {
		t.Fatalf("100 failures with a qualifying login: %q, want exempt", got)
	}
	exempt.Failures = 101
	if got := judge(rules, "203.0.113.7/32", exempt); got != SSHEdgeBan {
		t.Fatalf("101 failures with a qualifying login: %q, want a ban past the 10x ceiling", got)
	}
	exempt.Failures, exempt.AgedUsers = 11, 0
	if got := judge(rules, "203.0.113.7/32", exempt); got != SSHEdgeBan {
		t.Fatalf("no qualifying login: %q, want a ban", got)
	}
}

func TestJudgeGuardSparesAnAddressCarryingAQuarterOfAgedUsers(t *testing.T) {
	rules := edgeRules()
	shared := SSHEdgeFacts{Failures: 300, AgedUsers: 3, ActiveUsers: 11}
	if got := judge(rules, "203.0.113.7/32", shared); got != SSHEdgeSkipGuard {
		t.Fatalf("3 of 11 active users: %q, want the guard", got)
	}
	shared.ActiveUsers = 12
	if got := judge(rules, "203.0.113.7/32", shared); got != SSHEdgeBan {
		t.Fatalf("exactly a quarter is not more than a quarter: %q, want a ban past the exemption", got)
	}
	shared.ActiveUsers, shared.AgedUsers, shared.Failures = 7, 2, 200
	if got := judge(rules, "203.0.113.7/32", shared); got != SSHEdgeBan {
		t.Fatalf("two aged users buy no guard: %q, want a ban", got)
	}
	shared.AgedUsers, shared.ActiveUsers = 3, 0
	if got := judge(rules, "203.0.113.7/32", shared); got != SSHEdgeBan {
		t.Fatalf("no active users at all: %q, want a ban", got)
	}
}

// The guard spares each aged user's own exemption and no more: its ceiling
// grows with the users behind the address, so it is never unlimited.
func TestJudgeGuardHasACeilingOfOneExemptionPerAgedUser(t *testing.T) {
	rules := edgeRules()
	proxy := SSHEdgeFacts{Failures: 1000, AgedUsers: 10, ActiveUsers: 20}
	if got := judge(rules, "203.0.113.7/32", proxy); got != SSHEdgeSkipGuard {
		t.Fatalf("10 aged users, 1000 failures: %q, want the guard", got)
	}
	proxy.Failures = 1001
	if got := judge(rules, "203.0.113.7/32", proxy); got != SSHEdgeBan {
		t.Fatalf("10 aged users, 1001 failures: %q, want a ban past the guard's ceiling", got)
	}
}

func TestGuardNeedsActiveUsersOnlyWithEnoughAgedUsers(t *testing.T) {
	rules := edgeRules()
	if rules.GuardNeedsActiveUsers(2) || !rules.GuardNeedsActiveUsers(3) {
		t.Fatal("the platform-wide count is read only once the address has the guard's minimum of aged users")
	}
}

func TestNextSSHEdgeBanDoublesWithinTheKeepWindowUpToTheCap(t *testing.T) {
	rules := edgeRules()
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	if got := rules.NextBan(nil, now); got != 15*time.Minute {
		t.Fatalf("first ban = %s, want 15m", got)
	}
	steps := []time.Duration{30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour, 8 * time.Hour, 16 * time.Hour, 24 * time.Hour, 24 * time.Hour}
	previous := SSHEdgePreviousBan{Length: 15 * time.Minute, ExpiresAt: now.Add(-time.Minute)}
	for _, want := range steps {
		got := rules.NextBan(&previous, now)
		if got != want {
			t.Fatalf("after a %s ban: %s, want %s", previous.Length, got, want)
		}
		previous.Length = got
	}
}

func TestNextSSHEdgeBanStartsOverOnceTheKeepWindowHasPassed(t *testing.T) {
	rules := edgeRules()
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	kept := SSHEdgePreviousBan{Length: 8 * time.Hour, ExpiresAt: now.Add(-rules.Keep + time.Second)}
	if got := rules.NextBan(&kept, now); got != 16*time.Hour {
		t.Fatalf("a ban ended just inside 14 days: %s, want 16h", got)
	}
	gone := SSHEdgePreviousBan{Length: 8 * time.Hour, ExpiresAt: now.Add(-rules.Keep)}
	if got := rules.NextBan(&gone, now); got != 15*time.Minute {
		t.Fatalf("a ban ended 14 days ago: %s, want 15m", got)
	}
}

func TestQualifyingLoginNeedsAKeyAtLeastSevenDaysOld(t *testing.T) {
	rules := edgeRules()
	login := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	if !rules.QualifyingKeyAge(login.Add(-7*24*time.Hour), login) {
		t.Fatal("a key exactly 7 days old at login qualifies")
	}
	if rules.QualifyingKeyAge(login.Add(-7*24*time.Hour+time.Second), login) {
		t.Fatal("a key a second short of 7 days does not qualify")
	}
}

func TestInternalSourceRangesAreThePrivateAndCarrierRanges(t *testing.T) {
	want := map[string]bool{"10.0.0.0/8": true, "172.16.0.0/12": true, "192.168.0.0/16": true, "100.64.0.0/10": true, "fc00::/7": true}
	got := InternalSourceRanges()
	if len(got) != len(want) {
		t.Fatalf("ranges = %v", got)
	}
	for _, prefix := range got {
		if !want[prefix.String()] {
			t.Fatalf("unexpected range %s", prefix)
		}
	}
	got[0] = netip.MustParsePrefix("1.2.3.0/24")
	if InternalSourceRanges()[0].String() == "1.2.3.0/24" {
		t.Fatal("the ranges are returned as a copy")
	}
}

// The review's attack on PR 1003: three throwaway accounts open short
// forwards from X until X carries most of the day's sessions, then guess
// without limit. No guard may make X unbannable.
func TestJudgeThreeAccountsCannotBuyAnUnbannableAddress(t *testing.T) {
	rules := edgeRules()
	// Fresh keys: forwards count for nothing, however many.
	attack := SSHEdgeFacts{Failures: 100_000, AgedUsers: 0, ActiveUsers: 3}
	if got := judge(rules, "203.0.113.7/32", attack); got != SSHEdgeBan {
		t.Fatalf("three fresh accounts flooding sessions: %q, want a ban", got)
	}
	// Aged keys and the whole day's users: still capped at their exemptions.
	attack.AgedUsers = 3
	if got := judge(rules, "203.0.113.7/32", attack); got != SSHEdgeBan {
		t.Fatalf("three aged accounts with 100000 failures: %q, want a ban", got)
	}
}
