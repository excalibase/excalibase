package config

import (
	"errors"
	"fmt"
	"strings"
)

// CheckAdminHost refuses an admin-console fence that cannot work, and a cloud
// install whose host has no fence. The fence is Cloudflare Access, an explicit
// source allow-list (ADMIN_ALLOW_CIDRS), or both. A cloud install with no
// ADMIN_HOST boots with the console off (AdminConsoleDisabled). It refuses: a
// host that is not a bare hostname, an allow-list that cannot be read or would
// allow everyone, Access or allow-list settings without a host to fence, a
// cloud host with neither fence, or half of the Access pair, which would
// silently leave the console behind the host header alone.
func (c AppConfig) CheckAdminHost() error {
	for name, value := range map[string]string{"ADMIN_HOST": c.AdminHost, "ADMIN_ACCESS_TEAM_DOMAIN": c.AdminAccessTeamDomain} {
		if strings.ContainsAny(value, "/@ ") || strings.Contains(value, "://") {
			return fmt.Errorf("%s %q must be a bare hostname such as admin.example.com", name, value)
		}
	}
	if c.adminAllowErr != nil {
		return fmt.Errorf("ADMIN_ALLOW_CIDRS: %w", c.adminAllowErr)
	}
	if len(c.AdminAllowCIDRs) > 0 && c.AdminHost == "" {
		return errors.New("ADMIN_ALLOW_CIDRS needs ADMIN_HOST: there is no admin host to fence")
	}
	// A cloud install with a host must fence it: a host alone is only a header
	// an attacker can send straight to the origin.
	if c.IsCloud() && c.AdminHost != "" && len(c.AdminAllowCIDRs) == 0 && (c.AdminAccessTeamDomain == "" || c.AdminAccessAud == "") {
		return errors.New("ADMIN_HOST on a cloud install needs a fence: ADMIN_ACCESS_TEAM_DOMAIN and ADMIN_ACCESS_AUD (Cloudflare Access), or ADMIN_ALLOW_CIDRS (a source allow-list)")
	}
	if (c.AdminAccessTeamDomain == "") != (c.AdminAccessAud == "") {
		return errors.New("ADMIN_ACCESS_TEAM_DOMAIN and ADMIN_ACCESS_AUD must be set together")
	}
	if c.AdminAccessTeamDomain != "" && c.AdminHost == "" {
		return errors.New("ADMIN_ACCESS_TEAM_DOMAIN needs ADMIN_HOST: there is no admin host to put behind Access")
	}
	return c.AdminGitHub.check(c.AdminHost)
}

// AdminConsoleDisabled is whether the operator console is off: a cloud install
// with no ADMIN_HOST serves no /api/admin route at all, on any host, except the
// service-account routes. Self-hosted keeps serving it.
func (c AppConfig) AdminConsoleDisabled() bool {
	return c.IsCloud() && c.AdminHost == ""
}

// AdminOrigin is the page origin of the admin console, derived from ADMIN_HOST,
// or "" when none is set. The Studio session cookie is trusted from it. The
// scheme is the one the server already uses for that cookie: http only on a
// plain-http install (CookiesInsecure), https otherwise. ADMIN_HOST is a bare
// hostname, so a console on a non-default port is not matched.
func (c AppConfig) AdminOrigin() string {
	if c.AdminHost == "" {
		return ""
	}
	scheme := schemeHTTPS
	if c.CookiesInsecure() {
		scheme = "http" // a plain-http install: its pages send an http Origin
	}
	return scheme + "://" + c.AdminHost
}

// AdminAccessEnabled is whether the admin host demands a Cloudflare Access assertion.
func (c AppConfig) AdminAccessEnabled() bool {
	return c.AdminHost != "" && c.AdminAccessTeamDomain != "" && c.AdminAccessAud != ""
}
