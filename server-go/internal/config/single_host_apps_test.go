package config

import (
	"slices"
	"strings"
	"testing"
)

func singleHostHosting() AppConfig {
	return AppConfig{
		AppTmpPercent:   25,
		ProvisionerMode: "docker", DeploymentMode: "selfhosted", AppHostingEnabled: true,
		AppDomain: "apps.example.com", AppDiskToolsImage: "docker.io/excalibase/provisioning:1.4.0",
		SingleHostApps: SingleHostAppsConfig{
			SandboxRuntime: "runsc", NetworkPrefix: "excalibase-net-", VolumePrefix: "excalibase-vol-",
			EdgeContainer: "excalibase-edge", EdgeRoutesDir: "/var/lib/excalibase/app-routes",
			EdgeTLSAddress: "edge:443", ProbeBinary: "/usr/local/bin/excalibase-app-probe", EdgeTLS: "internal",
			LogMaxSize: "5m", LogMaxFiles: 3, EdgeCAURL: "http://edge:8081/root.crt", EdgeAliases: []string{"studio.example.com", "api.example.com"},
		},
	}
}

func TestLoadSingleHostApps(t *testing.T) {
	t.Setenv("APP_SANDBOX_RUNTIME", "none")
	t.Setenv("APP_EGRESS", "internet")
	t.Setenv("APP_NETWORK_PREFIX", "excalibase-net-")
	t.Setenv("APP_EDGE_TLS_ADDR", "edge:443")
	t.Setenv("APP_EDGE_TLS", "internal")
	t.Setenv("APP_EDGE_CA_URL", "http://edge:8081/root.crt")
	t.Setenv("APP_EDGE_ALIASES", " studio.localhost, api.localhost ,files.localhost")
	cfg := Load().SingleHostApps
	if !slices.Equal(cfg.EdgeAliases, []string{"studio.localhost", "api.localhost", "files.localhost"}) {
		t.Fatalf("edge aliases %v", cfg.EdgeAliases)
	}
	if cfg.SandboxRuntime != "" || !cfg.Egress || cfg.NetworkPrefix != "excalibase-net-" || cfg.EdgeTLSAddress != "edge:443" ||
		!cfg.EdgeIssuesLocally() || cfg.EdgeCAURL != "http://edge:8081/root.crt" {
		t.Fatalf("loaded %+v", cfg)
	}
	t.Setenv("APP_SANDBOX_RUNTIME", "")
	t.Setenv("APP_EGRESS", "")
	cfg = Load().SingleHostApps
	if cfg.SandboxRuntime != "runsc" || cfg.Egress || cfg.ProbeBinary != defaultAppProbeBinary || cfg.Userns != "auto" {
		t.Fatalf("defaults %+v", cfg)
	}
}

func TestAppDiskRootIsRead(t *testing.T) {
	t.Setenv("APP_DISK_ROOT", " /srv/excalibase-app-disks ")
	if got := Load().SingleHostApps.DiskRoot; got != "/srv/excalibase-app-disks" {
		t.Fatalf("APP_DISK_ROOT read as %q", got)
	}
	t.Setenv("APP_DISK_ROOT", "")
	if got := Load().SingleHostApps.DiskRoot; got != "" {
		t.Fatalf("unset APP_DISK_ROOT read as %q", got)
	}
}

func TestAppUsernsIsReadAndOnlyThreeValuesPass(t *testing.T) {
	t.Setenv("APP_USERNS", "per-app")
	if got := Load().SingleHostApps.Userns; got != "per-app" {
		t.Fatalf("APP_USERNS read as %q", got)
	}
	for _, ok := range []string{"auto", "per-app", "shared", ""} {
		cfg := singleHostHosting()
		cfg.SingleHostApps.Userns = ok
		if err := cfg.Validate(); err != nil {
			t.Errorf("APP_USERNS %q refused: %v", ok, err)
		}
	}
	cfg := singleHostHosting()
	cfg.SingleHostApps.Userns = "per_app"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "APP_USERNS") {
		t.Fatalf("a misspelt APP_USERNS passed: %v", err)
	}
}

func TestValidateSingleHostAppHosting(t *testing.T) {
	if err := singleHostHosting().Validate(); err != nil {
		t.Fatalf("a complete single-host config must pass without the Kubernetes ingress settings: %v", err)
	}
	cases := map[string]func(*AppConfig){
		"APP_DOMAIN":           func(c *AppConfig) { c.AppDomain = "" },
		"APP_NETWORK_PREFIX":   func(c *AppConfig) { c.SingleHostApps.NetworkPrefix = "" },
		"APP_VOLUME_PREFIX":    func(c *AppConfig) { c.SingleHostApps.VolumePrefix = "" },
		"APP_EDGE_CONTAINER":   func(c *AppConfig) { c.SingleHostApps.EdgeContainer = "" },
		"APP_EDGE_ROUTES_DIR":  func(c *AppConfig) { c.SingleHostApps.EdgeRoutesDir = "relative/dir" },
		"APP_EDGE_TLS_ADDR":    func(c *AppConfig) { c.SingleHostApps.EdgeTLSAddress = "edge" },
		"APP_PROBE_BINARY":     func(c *AppConfig) { c.SingleHostApps.ProbeBinary = "" },
		"APP_DISK_TOOLS_IMAGE": func(c *AppConfig) { c.AppDiskToolsImage = "" },
		"APP_EGRESS":           func(c *AppConfig) { c.SingleHostApps.EgressInvalid = "anything" },
		"APP_EDGE_TLS":         func(c *AppConfig) { c.SingleHostApps.EdgeTLS = "" },
		"APP_EDGE_CA_URL":      func(c *AppConfig) { c.SingleHostApps.EdgeCAURL = "" },
		"APP_EDGE_ALIASES":     func(c *AppConfig) { c.SingleHostApps.EdgeAliases = []string{"api.example.com", "not a host"} },
	}
	for env, mutate := range cases {
		cfg := singleHostHosting()
		mutate(&cfg)
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), env) {
			t.Errorf("%s: err = %v, want it named", env, err)
		}
	}
	off := singleHostHosting()
	off.AppHostingEnabled, off.SingleHostApps = false, SingleHostAppsConfig{}
	if err := off.Validate(); err != nil {
		t.Fatalf("with apps off nothing is needed: %v", err)
	}
}

// An edge on a public CA needs no root handed out.
func TestAnACMEEdgeNeedsNoCAURL(t *testing.T) {
	cfg := singleHostHosting()
	cfg.SingleHostApps.EdgeTLS, cfg.SingleHostApps.EdgeCAURL = "admin@example.com", ""
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestEdgeIssuesLocallyOnlyWithItsOwnCA(t *testing.T) {
	if (SingleHostAppsConfig{EdgeTLS: "admin@example.com"}).EdgeIssuesLocally() {
		t.Fatal("an ACME edge counted as its own CA")
	}
}

// EXC-732: app logs rotate; the cap is the size times the number of files.
func TestAppLogRotationDefaultsAndIsValidated(t *testing.T) {
	apps := Load().SingleHostApps
	if apps.LogMaxSize != "5m" || apps.LogMaxFiles != 3 {
		t.Fatalf("defaults %q x %d, want 5m x 3", apps.LogMaxSize, apps.LogMaxFiles)
	}
	t.Setenv("APP_LOG_MAX_SIZE", "2m")
	t.Setenv("APP_LOG_MAX_FILES", "4")
	if apps = Load().SingleHostApps; apps.LogMaxSize != "2m" || apps.LogMaxFiles != 4 {
		t.Fatalf("read %q x %d", apps.LogMaxSize, apps.LogMaxFiles)
	}
	for env, bad := range map[string][]string{
		"APP_LOG_MAX_SIZE":  {"big", "0m", "5", "-1m", "5mb"},
		"APP_LOG_MAX_FILES": {"0", "101", "x", "-2"},
	} {
		for _, value := range bad {
			t.Setenv("APP_LOG_MAX_SIZE", "5m")
			t.Setenv("APP_LOG_MAX_FILES", "3")
			t.Setenv(env, value)
			cfg := singleHostHosting()
			cfg.SingleHostApps.LogMaxSize = Load().SingleHostApps.LogMaxSize
			cfg.SingleHostApps.LogMaxFiles = Load().SingleHostApps.LogMaxFiles
			if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), env) {
				t.Errorf("%s=%q passed validation: %v", env, value, err)
			}
		}
	}
}

func TestTheEgressLimiterImageMustBePinnedByDigest(t *testing.T) {
	cfg := singleHostHosting()
	cfg.SingleHostApps.EgressLimiterImage = "docker.io/excalibase/egress-limiter:1"
	if err := cfg.validateSingleHostApps(); err == nil || !strings.Contains(err.Error(), "APP_EGRESS_LIMITER_IMAGE") {
		t.Fatalf("a tag is mutable: %v", err)
	}
	cfg.SingleHostApps.EgressLimiterImage = "docker.io/excalibase/egress-limiter:1@sha256:" + strings.Repeat("ab", 32)
	if err := cfg.validateSingleHostApps(); err != nil {
		t.Fatalf("a pinned image: %v", err)
	}
	cfg.SingleHostApps.EgressLimiterImage = ""
	if err := cfg.validateSingleHostApps(); err != nil {
		t.Fatalf("no limiter is allowed (apps that need a cap are then refused): %v", err)
	}
}
