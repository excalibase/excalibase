package config

import (
	"net/url"
	"strings"
)

// PlatformHosts are the install's own hosts and domains, which no customer may take as a custom domain of an
// app or a site (EXC-1098): the apps domain, the database endpoint domain, the API, Studio and admin hosts and
// the sites base domain. Empty settings add nothing.
func (c AppConfig) PlatformHosts() []string {
	hosts := []string{c.AppDomain, c.DBEndpointDomain, c.AdminHost, c.Sites.BaseDomain}
	for _, raw := range []string{c.PublicBaseURL, c.StudioURL} {
		if parsed, err := url.Parse(strings.TrimSpace(raw)); err == nil && parsed.Hostname() != "" {
			hosts = append(hosts, parsed.Hostname())
		}
	}
	kept := hosts[:0]
	for _, host := range hosts {
		if host = strings.ToLower(strings.TrimSpace(host)); host != "" {
			kept = append(kept, host)
		}
	}
	return kept
}
