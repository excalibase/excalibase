package config

import (
	"os"
	"reflect"
	"testing"
	"time"
)

const (
	testCORSFmt = "parseCORSOrigins: got %v, want %v"
	testBCom    = "http://b.com"
	testACom    = "http://a.com"
)

func TestLoadDefaults(t *testing.T) {
	cfg := Load()
	if cfg.Port != "24005" {
		t.Errorf("port: got %s, want 24005", cfg.Port)
	}
	if cfg.StoragePath != "../provisioning-data" {
		t.Errorf("storagePath: got %s", cfg.StoragePath)
	}
	if cfg.LogLevel != "debug" {
		t.Errorf("logLevel: got %s", cfg.LogLevel)
	}
}

func TestLoadFromEnv(t *testing.T) {
	os.Setenv("PORT", "9999")
	os.Setenv("STORAGE_PATH", "/tmp/test-data")
	os.Setenv("LOG_LEVEL", "info")
	defer func() {
		os.Unsetenv("PORT")
		os.Unsetenv("STORAGE_PATH")
		os.Unsetenv("LOG_LEVEL")
	}()

	cfg := Load()
	if cfg.Port != "9999" {
		t.Errorf("port: got %s, want 9999", cfg.Port)
	}
	if cfg.StoragePath != "/tmp/test-data" {
		t.Errorf("storagePath: got %s", cfg.StoragePath)
	}
	if cfg.LogLevel != "info" {
		t.Errorf("logLevel: got %s", cfg.LogLevel)
	}
}

func TestLoadDenoDefaults(t *testing.T) {
	cfg := Load()
	if cfg.DenoRuntimeURL != "http://deno-runtime.serverless.svc.cluster.local:8000" {
		t.Errorf("DenoRuntimeURL: got %s", cfg.DenoRuntimeURL)
	}
	if cfg.DenoNamespace != "serverless" {
		t.Errorf("DenoNamespace: got %s", cfg.DenoNamespace)
	}
	if cfg.DenoRuntimeImage != "" {
		t.Errorf("DenoRuntimeImage: got %s, want no default", cfg.DenoRuntimeImage)
	}
	if cfg.DenoRuntimeSecret != "" {
		t.Errorf("DenoRuntimeSecret: expected empty default, got %s", cfg.DenoRuntimeSecret)
	}
}

func TestLoadDenoFromEnv(t *testing.T) {
	os.Setenv("DENO_RUNTIME_URL", "http://custom-deno:9000")
	os.Setenv("DENO_RUNTIME_SECRET", "mysecret")
	os.Setenv("DENO_NAMESPACE", "custom-ns")
	os.Setenv("DENO_RUNTIME_IMAGE", "my-org/deno:v2")
	defer func() {
		os.Unsetenv("DENO_RUNTIME_URL")
		os.Unsetenv("DENO_RUNTIME_SECRET")
		os.Unsetenv("DENO_NAMESPACE")
		os.Unsetenv("DENO_RUNTIME_IMAGE")
	}()

	cfg := Load()
	if cfg.DenoRuntimeURL != "http://custom-deno:9000" {
		t.Errorf("DenoRuntimeURL: got %s", cfg.DenoRuntimeURL)
	}
	if cfg.DenoRuntimeSecret != "mysecret" {
		t.Errorf("DenoRuntimeSecret: got %s", cfg.DenoRuntimeSecret)
	}
	if cfg.DenoNamespace != "custom-ns" {
		t.Errorf("DenoNamespace: got %s", cfg.DenoNamespace)
	}
	if cfg.DenoRuntimeImage != "my-org/deno:v2" {
		t.Errorf("DenoRuntimeImage: got %s", cfg.DenoRuntimeImage)
	}
}

// --- parseCORSOrigins ---

// TestParseCORSOriginsEmpty and TestParseCORSOriginsAllEmpty removed:
// parseCORSOrigins now calls log.Fatal on empty/all-empty input.
// The Load() function always provides a non-empty default.

func TestParseCORSOriginsWildcard(t *testing.T) {
	got := parseCORSOrigins("*")
	want := []string{"*"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parseCORSOrigins(%q) = %v, want %v", "*", got, want)
	}
}

func TestParseCORSOriginsSingle(t *testing.T) {
	got := parseCORSOrigins("http://localhost:3000")
	want := []string{"http://localhost:3000"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf(testCORSFmt, got, want)
	}
}

func TestParseCORSOriginsMultiple(t *testing.T) {
	got := parseCORSOrigins("http://a.com,http://b.com")
	want := []string{testACom, testBCom}
	if !reflect.DeepEqual(got, want) {
		t.Errorf(testCORSFmt, got, want)
	}
}

func TestParseCORSOriginsTrimsSpaces(t *testing.T) {
	got := parseCORSOrigins("http://a.com, http://b.com ")
	want := []string{testACom, testBCom}
	if !reflect.DeepEqual(got, want) {
		t.Errorf(testCORSFmt, got, want)
	}
}

func TestParseCORSOriginsSkipsEmptyParts(t *testing.T) {
	got := parseCORSOrigins("http://a.com,,http://b.com")
	want := []string{testACom, testBCom}
	if !reflect.DeepEqual(got, want) {
		t.Errorf(testCORSFmt, got, want)
	}
}

// --- CORS_ORIGINS env var integration ---

func TestLoadCORSOriginsFromEnv(t *testing.T) {
	os.Setenv("CORS_ORIGINS", "http://app.example.com,http://admin.example.com")
	defer os.Unsetenv("CORS_ORIGINS")

	cfg := Load()
	want := []string{"http://app.example.com", "http://admin.example.com"}
	if !reflect.DeepEqual(cfg.CORSOrigins, want) {
		t.Errorf("CORSOrigins: got %v, want %v", cfg.CORSOrigins, want)
	}
}

func TestLoadCORSOriginsDefaultsToAppOrigin(t *testing.T) {
	os.Unsetenv("CORS_ORIGINS")
	cfg := Load()
	if len(cfg.CORSOrigins) != 1 || cfg.CORSOrigins[0] != "https://app.excalibase.io" {
		t.Errorf("CORSOrigins default: got %v, want [https://app.excalibase.io]", cfg.CORSOrigins)
	}
}

func TestLoadFnEgressDefaultHosts(t *testing.T) {
	if cfg := Load(); cfg.FnEgressDefaultHosts != "" {
		t.Fatalf("default must be empty (no egress), got %q", cfg.FnEgressDefaultHosts)
	}
	os.Setenv("EXCALIBASE_FN_EGRESS_DEFAULT_HOSTS", "*.amazonaws.com,api.stripe.com")
	defer os.Unsetenv("EXCALIBASE_FN_EGRESS_DEFAULT_HOSTS")
	if cfg := Load(); cfg.FnEgressDefaultHosts != "*.amazonaws.com,api.stripe.com" {
		t.Fatalf("FnEgressDefaultHosts: got %q", cfg.FnEgressDefaultHosts)
	}
}

func TestLoadJWTRequireAud(t *testing.T) {
	os.Unsetenv("JWT_REQUIRE_AUD")
	if !Load().JWTRequireAud {
		t.Error("JWTRequireAud must default to true")
	}
	t.Setenv("JWT_REQUIRE_AUD", "false")
	if Load().JWTRequireAud {
		t.Error("JWT_REQUIRE_AUD=false must disable the audience check")
	}
	t.Setenv("JWT_REQUIRE_AUD", "true")
	if !Load().JWTRequireAud {
		t.Error("JWT_REQUIRE_AUD=true must enable the audience check")
	}
}

func TestLoadAppHostingEnabled(t *testing.T) {
	os.Unsetenv("APP_HOSTING_ENABLED")
	if Load().AppHostingEnabled {
		t.Error("AppHostingEnabled must default to false")
	}
	t.Setenv("APP_HOSTING_ENABLED", "true")
	if !Load().AppHostingEnabled {
		t.Error("APP_HOSTING_ENABLED=true must enable app hosting")
	}
	t.Setenv("APP_HOSTING_ENABLED", "1")
	if Load().AppHostingEnabled {
		t.Error("only the exact value \"true\" may enable app hosting")
	}
	t.Setenv("APP_HOSTING_ENABLED", "TRUE")
	if Load().AppHostingEnabled {
		t.Error("only the exact value \"true\" may enable app hosting")
	}
}

func TestLoadJWTAudPrefix(t *testing.T) {
	os.Unsetenv("AUTH_AUD_PREFIX")
	if got := Load().JWTAudPrefix; got != "excalibase:" {
		t.Errorf("JWTAudPrefix default: got %q, want %q", got, "excalibase:")
	}
	t.Setenv("AUTH_AUD_PREFIX", "acme:")
	if got := Load().JWTAudPrefix; got != "acme:" {
		t.Errorf("JWTAudPrefix from env: got %q, want %q", got, "acme:")
	}
}

func TestLoadAppRuntimeClass(t *testing.T) {
	t.Setenv("APP_RUNTIME_CLASS", "")
	if got := Load().AppRuntimeClass; got != "gvisor" {
		t.Errorf("AppRuntimeClass default = %q, want gvisor", got)
	}
	t.Setenv("APP_RUNTIME_CLASS", "gvisor-kvm")
	if got := Load().AppRuntimeClass; got != "gvisor-kvm" {
		t.Errorf("AppRuntimeClass = %q, want gvisor-kvm", got)
	}
}

// EXC-631: the MOCO operator is there only where the chart says so (mysql.enabled).
func TestLoadMySQLEnabled(t *testing.T) {
	os.Unsetenv("MYSQL_ENABLED")
	os.Unsetenv("FEATURE_MYSQL")
	if cfg := Load(); cfg.MySQLEnabled || cfg.MySQLInstalled() {
		t.Error("MySQL must default to off")
	}
	t.Setenv("MYSQL_ENABLED", "true")
	if cfg := Load(); !cfg.MySQLEnabled || !cfg.MySQLInstalled() {
		t.Error("MYSQL_ENABLED=true must say MOCO is installed")
	}
	t.Setenv("MYSQL_ENABLED", "yes")
	if Load().MySQLEnabled {
		t.Error("only the exact value \"true\" may enable MySQL")
	}
	// The removed FEATURE_MYSQL says nothing about MOCO any more (EXC-902).
	t.Setenv("MYSQL_ENABLED", "")
	t.Setenv("FEATURE_MYSQL", "true")
	if Load().MySQLInstalled() {
		t.Error("FEATURE_MYSQL no longer counts MySQL clusters; MYSQL_ENABLED does")
	}
}

// EXC-394: DocumentDB is offered only where the chart says it is installed.
func TestLoadDocumentDBEnabled(t *testing.T) {
	os.Unsetenv("DOCUMENTDB_ENABLED")
	if Load().DocumentDBEnabled {
		t.Error("DocumentDBEnabled must default to false")
	}
	t.Setenv("DOCUMENTDB_ENABLED", "true")
	if !Load().DocumentDBEnabled {
		t.Error("DOCUMENTDB_ENABLED=true must enable DocumentDB")
	}
	t.Setenv("DOCUMENTDB_ENABLED", "yes")
	if Load().DocumentDBEnabled {
		t.Error("only the exact value \"true\" may enable DocumentDB")
	}
}

// EXC-906: a chart that migrates in a pre-upgrade Job turns boot migration off.
func TestMigrationsAtBootDefaultsOn(t *testing.T) {
	t.Setenv("MIGRATIONS_AT_BOOT", "")
	if !Load().MigrationsAtBoot {
		t.Fatal("single host and docker migrate at boot unless told not to")
	}
}

func TestMigrationsAtBootCanBeTurnedOff(t *testing.T) {
	t.Setenv("MIGRATIONS_AT_BOOT", "false")
	if Load().MigrationsAtBoot {
		t.Fatal("MIGRATIONS_AT_BOOT=false must stop boot migration")
	}
}

// EXC-906: how long a stopping pod lets in-flight requests finish.
func TestShutdownTimeoutDefault(t *testing.T) {
	t.Setenv("SHUTDOWN_TIMEOUT", "")
	if got := Load().ShutdownTimeout; got != 30*time.Second {
		t.Fatalf("ShutdownTimeout = %v, want 30s", got)
	}
}

func TestShutdownTimeoutFromEnv(t *testing.T) {
	t.Setenv("SHUTDOWN_TIMEOUT", "45s")
	if got := Load().ShutdownTimeout; got != 45*time.Second {
		t.Fatalf("ShutdownTimeout = %v, want 45s", got)
	}
}

func TestShutdownDrainDelayDefaultsByProvisioner(t *testing.T) {
	t.Setenv("SHUTDOWN_DRAIN_DELAY", "")
	t.Setenv("PROVISIONER_MODE", "k8s")
	if got := Load().ShutdownDrainDelay; got != 5*time.Second {
		t.Fatalf("k8s drain delay = %v, want 5s: the Service needs time to drop the pod", got)
	}
	t.Setenv("PROVISIONER_MODE", "docker")
	if got := Load().ShutdownDrainDelay; got != 0 {
		t.Fatalf("single-host drain delay = %v, want 0: nothing routes by readiness there", got)
	}
}

func TestShutdownDrainDelayFromEnv(t *testing.T) {
	t.Setenv("PROVISIONER_MODE", "docker")
	t.Setenv("SHUTDOWN_DRAIN_DELAY", "8s")
	if got := Load().ShutdownDrainDelay; got != 8*time.Second {
		t.Fatalf("drain delay = %v, want 8s", got)
	}
}

// EXC-902: with FEATURE_MYSQL gone, new MySQL projects are offered where MOCO is
// installed (Kubernetes) and always on a single host, which runs its own.
func TestMySQLCreationOn(t *testing.T) {
	cases := map[string]struct {
		cfg  AppConfig
		want bool
	}{
		"kubernetes without the operator": {AppConfig{ProvisionerMode: "k8s"}, false},
		"kubernetes with the operator":    {AppConfig{ProvisionerMode: "k8s", MySQLEnabled: true}, true},
		"single host":                     {AppConfig{ProvisionerMode: "docker"}, true},
	}
	for name, tc := range cases {
		if got := tc.cfg.MySQLCreationOn(); got != tc.want {
			t.Errorf("%s: MySQLCreationOn = %v, want %v", name, got, tc.want)
		}
	}
}

// EXC-1155: how long a customer migration may run in the background, one value for every plan.
func TestMigrationBackgroundTimeoutDefaultAndEnv(t *testing.T) {
	t.Setenv("MIGRATION_BACKGROUND_TIMEOUT", "")
	if got := Load().MigrationBackgroundTimeout; got != 15*time.Minute {
		t.Fatalf("MigrationBackgroundTimeout = %v, want 15m", got)
	}
	t.Setenv("MIGRATION_BACKGROUND_TIMEOUT", "30m")
	if got := Load().MigrationBackgroundTimeout; got != 30*time.Minute {
		t.Fatalf("MigrationBackgroundTimeout = %v, want 30m", got)
	}
}
