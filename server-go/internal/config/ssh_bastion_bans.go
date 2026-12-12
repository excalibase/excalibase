package config

import (
	"fmt"
	"net/netip"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// envSSHBastionNeverBan lists the addresses and ranges the SSH bastion's port
// never bans after failed logins, comma separated (EXC-966). The private and
// carrier-grade NAT ranges are always spared and need no entry.
const envSSHBastionNeverBan = "SSH_BASTION_NEVER_BAN"

// SSHBastionEdgeBanRules are the approved ban rules with the operator's
// never-ban list. An entry that does not parse is refused by name.
func SSHBastionEdgeBanRules(getenv func(string) string) (domain.SSHEdgeBanRules, error) {
	rules := domain.DefaultSSHEdgeBanRules()
	raw := getenv(envSSHBastionNeverBan)
	if strings.TrimSpace(raw) == "" {
		return rules, nil
	}
	for _, field := range strings.Split(raw, ",") {
		prefix, err := parseNeverBan(strings.TrimSpace(field))
		if err != nil {
			return domain.SSHEdgeBanRules{}, fmt.Errorf("%s: %q is not an address or CIDR range", envSSHBastionNeverBan, strings.TrimSpace(field))
		}
		rules.NeverBan = append(rules.NeverBan, prefix)
	}
	return rules, nil
}

// parseNeverBan takes an address or a range with no host bits set.
func parseNeverBan(text string) (netip.Prefix, error) {
	if addr, err := netip.ParseAddr(text); err == nil {
		addr = addr.Unmap()
		return netip.PrefixFrom(addr, addr.BitLen()), nil
	}
	prefix, err := netip.ParsePrefix(text)
	if err != nil {
		return netip.Prefix{}, err
	}
	if prefix.Masked() != prefix {
		return netip.Prefix{}, fmt.Errorf("host bits set in %s", prefix)
	}
	return prefix, nil
}
