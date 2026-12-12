package config

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func envWith(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func TestSSHBastionEdgeBanRules_UnsetIsTheDefaults(t *testing.T) {
	rules, err := SSHBastionEdgeBanRules(envWith(nil))
	if err != nil {
		t.Fatal(err)
	}
	want := domain.DefaultSSHEdgeBanRules()
	if rules.Threshold != want.Threshold || rules.FirstBan != want.FirstBan || len(rules.NeverBan) != 0 {
		t.Fatalf("rules = %+v", rules)
	}
}

func TestSSHBastionEdgeBanRules_ReadsTheNeverBanList(t *testing.T) {
	rules, err := SSHBastionEdgeBanRules(envWith(map[string]string{envSSHBastionNeverBan: " 198.51.100.0/24, 2001:db8::/48 ,203.0.113.9"}))
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(rules.NeverBan))
	for i, prefix := range rules.NeverBan {
		got[i] = prefix.String()
	}
	if strings.Join(got, ",") != "198.51.100.0/24,2001:db8::/48,203.0.113.9/32" {
		t.Fatalf("never-ban = %v", got)
	}
}

func TestSSHBastionEdgeBanRules_RefusesABadEntryByName(t *testing.T) {
	for _, raw := range []string{"not-an-address", "198.51.100.0/33", "198.51.100.0/24,,", "203.0.113.1/24"} {
		_, err := SSHBastionEdgeBanRules(envWith(map[string]string{envSSHBastionNeverBan: raw}))
		if err == nil || !strings.Contains(err.Error(), envSSHBastionNeverBan) {
			t.Errorf("%q: error %v, want one naming %s", raw, err, envSSHBastionNeverBan)
		}
	}
}
