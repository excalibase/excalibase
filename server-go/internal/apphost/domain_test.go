package apphost_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

func TestNormalizeCustomDomain(t *testing.T) {
	for raw, want := range map[string]string{
		"shop.example.com":       "shop.example.com",
		"Shop.Example.COM.":      "shop.example.com",
		"a.b.shop.example.co.uk": "a.b.shop.example.co.uk",
		// A pasted URL keeps only its host.
		"https://shop.example.com":           "shop.example.com",
		"http://Shop.Example.com/":           "shop.example.com",
		"https://shop.example.com/a/b?x=1#y": "shop.example.com",
		"shop.example.com/landing":           "shop.example.com",
		// An internationalised name is stored in its ASCII (punycode) form.
		"bücher.example.com": "xn--bcher-kva.example.com",
	} {
		got, err := apphost.NormalizeCustomDomain(raw, "apps.excalibase.io")
		if err != nil || got != want {
			t.Errorf("NormalizeCustomDomain(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, bad := range []string{
		"", "example.com", "example.co.uk", "co.uk", "com",
		"*.example.com", "10.0.0.1", "shop example.com", "shop_x.example.com",
		"-shop.example.com", strings.Repeat("a", 64) + ".example.com",
		"web-p1.apps.excalibase.io", "apps.excalibase.io", "https://", "ftp://shop.example.com",
		"shop.example.com:8443", "https://user@shop.example.com",
	} {
		if _, err := apphost.NormalizeCustomDomain(bad, "apps.excalibase.io"); !errors.Is(err, apphost.ErrInvalidDomain) {
			t.Errorf("NormalizeCustomDomain(%q) = %v, want ErrInvalidDomain", bad, err)
		}
	}
}

// A wildcard cannot be proven with one CNAME; it gets its own answer rather
// than "not a host name".
func TestNormalizeCustomDomainExplainsWildcards(t *testing.T) {
	for _, raw := range []string{"*.example.com", "https://*.shop.example.com/"} {
		_, err := apphost.NormalizeCustomDomain(raw, "apps.excalibase.io")
		if !errors.Is(err, apphost.ErrInvalidDomain) || !strings.Contains(err.Error(), "wildcard") {
			t.Errorf("NormalizeCustomDomain(%q) = %v, want a wildcard refusal", raw, err)
		}
	}
}

func TestDomainRoutable(t *testing.T) {
	for status, want := range map[string]bool{
		apphost.DomainPending: false, apphost.DomainIssuing: true, apphost.DomainActive: true,
		apphost.DomainIssueFailed: true, apphost.DomainDetached: false,
	} {
		if got := apphost.DomainRoutable(status); got != want {
			t.Errorf("DomainRoutable(%s) = %v", status, got)
		}
	}
}

// EXC-1098: an app may not take one of the platform's own addresses as a custom domain.
func TestCheckPlatformHostRefusesOwnAddresses(t *testing.T) {
	reserved := []string{"api.platform.test", "studio.platform.test", "admin.platform.test", "sites.platform.test", " ", "DB.Platform.Test"}
	for _, host := range []string{
		"api.platform.test", "x.api.platform.test", "studio.platform.test", "admin.platform.test", "a.b.admin.platform.test",
		"sites.platform.test", "shop.sites.platform.test", "db.platform.test", "p1.db.platform.test",
		"x.excalibase.io", "www.excalibase.com", "a.b.excalibase.co.uk",
	} {
		err := apphost.CheckPlatformHost(host, reserved)
		if !errors.Is(err, apphost.ErrInvalidDomain) || !strings.Contains(err.Error(), "platform address") {
			t.Errorf("CheckPlatformHost(%q) = %v, want a platform-address refusal", host, err)
		}
		if err != nil && strings.Contains(err.Error(), "platform.test") {
			t.Errorf("CheckPlatformHost(%q) names a platform host: %v", host, err)
		}
	}
	for _, host := range []string{"www.example.com", "notexcalibase.io", "shop.excalibase-fan.com", "api.platform.test.example.com", "xapi.platform.test", "platform.test"} {
		if err := apphost.CheckPlatformHost(host, reserved); err != nil {
			t.Errorf("CheckPlatformHost(%q) = %v, want accepted", host, err)
		}
	}
}

// A refusal never suggests a name that would be refused in turn.
func TestNormalizeCustomDomainSuggestsOnlyUsableNames(t *testing.T) {
	for raw, want := range map[string]string{
		"localhost":         "is not a full domain name",
		"https://example/x": "is not a full domain name",
		"excalibase.io":     "this is a platform address",
		"excalibase.com":    "this is a platform address",
		"apps.example.net":  "under the platform's own domain",
		"example.org":       "use a subdomain such as www.example.org",
	} {
		platform := "apps.excalibase.io"
		if raw == "apps.example.net" {
			platform = "apps.example.net"
		}
		_, err := apphost.NormalizeCustomDomain(raw, platform)
		if !errors.Is(err, apphost.ErrInvalidDomain) || !strings.Contains(err.Error(), want) {
			t.Errorf("NormalizeCustomDomain(%q) = %v, want %q", raw, err, want)
		}
		if err != nil && raw != "example.org" && strings.Contains(err.Error(), "use a subdomain") {
			t.Errorf("NormalizeCustomDomain(%q) suggests a name: %v", raw, err)
		}
	}
}
