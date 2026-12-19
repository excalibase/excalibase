package config

import (
	"strings"
	"testing"
)

func TestCheckAdminHost(t *testing.T) {
	cases := []struct {
		name string
		cfg  AppConfig
		ok   bool
	}{
		{"unset is fine", AppConfig{}, true},
		{"a host alone is fine", AppConfig{AppTmpPercent: 25, AdminHost: "admin.excalibase.io"}, true},
		{"a host behind Access is fine", AppConfig{AppTmpPercent: 25, AdminHost: "admin.excalibase.io", AdminAccessTeamDomain: "team.cloudflareaccess.com", AdminAccessAud: "aud"}, true},
		{"a URL is not a host", AppConfig{AppTmpPercent: 25, AdminHost: "https://admin.excalibase.io"}, false},
		{"a path is not a host", AppConfig{AppTmpPercent: 25, AdminHost: "admin.excalibase.io/x"}, false},
		{"a team URL is not a team domain", AppConfig{AppTmpPercent: 25, AdminHost: "a.test", AdminAccessTeamDomain: "https://team.cloudflareaccess.com", AdminAccessAud: "aud"}, false},
		{"a team without an AUD would trust any application", AppConfig{AppTmpPercent: 25, AdminHost: "a.test", AdminAccessTeamDomain: "team.cloudflareaccess.com"}, false},
		{"an AUD without a team", AppConfig{AppTmpPercent: 25, AdminHost: "a.test", AdminAccessAud: "aud"}, false},
		{"Access without a host to fence", AppConfig{AppTmpPercent: 25, AdminAccessTeamDomain: "team.cloudflareaccess.com", AdminAccessAud: "aud"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.cfg.CheckAdminHost(); (err == nil) != tc.ok {
				t.Fatalf("err = %v, want ok=%v", err, tc.ok)
			}
		})
	}
}

// EXC-757: a cloud install holds other customers' data, so the fence fails
// closed. With no ADMIN_HOST the install boots with no admin console at all;
// with a host it boots only behind Access (team and AUD). Self-hosted is unchanged.
func TestCheckAdminHost_CloudFailsClosed(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg AppConfig
		ok  bool
	}{
		"no host: boots with the console off": {AppConfig{AppTmpPercent: 25, DeploymentMode: "cloud"}, true},
		"host behind Access":                  {AppConfig{AppTmpPercent: 25, DeploymentMode: "cloud", AdminHost: "admin.excalibase.io", AdminAccessTeamDomain: "team.cloudflareaccess.com", AdminAccessAud: "aud"}, true},
		"host alone refuses to boot":          {AppConfig{AppTmpPercent: 25, DeploymentMode: "cloud", AdminHost: "admin.excalibase.io"}, false},
		"host without AUD refuses to boot":    {AppConfig{AppTmpPercent: 25, DeploymentMode: "cloud", AdminHost: "admin.excalibase.io", AdminAccessTeamDomain: "team.cloudflareaccess.com"}, false},
		"host without team refuses to boot":   {AppConfig{AppTmpPercent: 25, DeploymentMode: "cloud", AdminHost: "admin.excalibase.io", AdminAccessAud: "aud"}, false},
		"Access without a host refuses":       {AppConfig{AppTmpPercent: 25, DeploymentMode: "cloud", AdminAccessTeamDomain: "team.cloudflareaccess.com", AdminAccessAud: "aud"}, false},
		"self-hosted with nothing boots":      {AppConfig{AppTmpPercent: 25, DeploymentMode: "selfhosted"}, true},
		"self-hosted with a host alone boots": {AppConfig{AppTmpPercent: 25, DeploymentMode: "selfhosted", AdminHost: "admin.example.com"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			err := tc.cfg.CheckAdminHost()
			if (err == nil) != tc.ok {
				t.Fatalf("err = %v, want ok=%v", err, tc.ok)
			}
			if err != nil && !strings.Contains(err.Error(), "ADMIN_") {
				t.Errorf("the refusal does not name what to set: %v", err)
			}
		})
	}
}

func TestAdminConsoleDisabled(t *testing.T) {
	if !(AppConfig{AppTmpPercent: 25, DeploymentMode: "cloud"}).AdminConsoleDisabled() {
		t.Fatal("a cloud install with no admin host has no console")
	}
	for name, cfg := range map[string]AppConfig{
		"cloud with a host": {DeploymentMode: "cloud", AdminHost: "admin.excalibase.io"},
		"self-hosted":       {DeploymentMode: "selfhosted"},
	} {
		if cfg.AdminConsoleDisabled() {
			t.Errorf("%s: the console must stay available", name)
		}
	}
}

func TestAdminAccessEnabled(t *testing.T) {
	if (AppConfig{AppTmpPercent: 25, AdminHost: "a.test"}).AdminAccessEnabled() {
		t.Fatal("a host alone is not Access")
	}
	if !(AppConfig{AppTmpPercent: 25, AdminHost: "a.test", AdminAccessTeamDomain: "t.cloudflareaccess.com", AdminAccessAud: "x"}).AdminAccessEnabled() {
		t.Fatal("host, team and AUD together are Access")
	}
}

func TestAdminOriginIsDerivedFromTheHost(t *testing.T) {
	if got := (AppConfig{AppTmpPercent: 25, AdminHost: "admin.excalibase.io"}).AdminOrigin(); got != "https://admin.excalibase.io" {
		t.Fatalf("got %q", got)
	}
	if got := (AppConfig{}).AdminOrigin(); got != "" {
		t.Fatalf("no host must trust no origin, got %q", got)
	}
}

// A plain-http install (STUDIO_URL is http, or the insecure-cookie opt-out) serves the console over http too, so its
// pages send an http Origin; the trusted origin follows the scheme the server already uses for the session cookie.
func TestAdminOriginFollowsTheSchemeOfTheInstall(t *testing.T) {
	cases := []struct {
		name string
		cfg  AppConfig
		want string
	}{
		{"https Studio", AppConfig{AdminHost: "admin.excalibase.io", StudioURL: "https://studio.excalibase.io"}, "https://admin.excalibase.io"},
		{"no Studio URL keeps https", AppConfig{AdminHost: "admin.excalibase.io"}, "https://admin.excalibase.io"},
		{"http Studio", AppConfig{AdminHost: "admin.lab.test", StudioURL: "http://studio.lab.test"}, "http://admin.lab.test"},
		{"insecure cookies", AppConfig{AdminHost: "admin.lab.test", InsecureCookies: true}, "http://admin.lab.test"},
		{"no host", AppConfig{StudioURL: "http://studio.lab.test"}, ""},
	}
	for _, c := range cases {
		if got := c.cfg.AdminOrigin(); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// EXC-987: GitHub allows one callback per OAuth app, so the admin host's GitHub sign-in is its own app.
func TestCheckAdminHost_AdminGitHubApp(t *testing.T) {
	host := AppConfig{AppTmpPercent: 25, AdminHost: "admin.excalibase.io"}
	for name, tc := range map[string]struct {
		id, secret string
		withHost   bool
		ok         bool
	}{
		"none":                {withHost: true, ok: true},
		"none, no host":       {ok: true},
		"both with a host":    {id: "id", secret: "secret", withHost: true, ok: true},
		"id without secret":   {id: "id", withHost: true},
		"secret without id":   {secret: "secret", withHost: true},
		"both without a host": {id: "id", secret: "secret"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := AppConfig{AppTmpPercent: 25}
			if tc.withHost {
				cfg = host
			}
			cfg.AdminGitHub = AdminGitHubApp{ClientID: tc.id, ClientSecret: tc.secret}
			if err := cfg.CheckAdminHost(); (err == nil) != tc.ok {
				t.Fatalf("err = %v, want ok=%v", err, tc.ok)
			}
		})
	}
}

func TestLoadReadsTheAdminGitHubApp(t *testing.T) {
	t.Setenv("ADMIN_GITHUB_CLIENT_ID", " admin-id ")
	t.Setenv("ADMIN_GITHUB_CLIENT_SECRET", " admin-secret ")
	cfg := Load()
	if cfg.AdminGitHub != (AdminGitHubApp{ClientID: "admin-id", ClientSecret: "admin-secret"}) {
		t.Fatalf("got %q / secret set %v", cfg.AdminGitHub.ClientID, cfg.AdminGitHub.ClientSecret != "")
	}
}
