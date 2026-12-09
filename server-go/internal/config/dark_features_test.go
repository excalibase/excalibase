package config

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/features"
)

// EXC-554: a feature that ships dark is off until its variable says exactly "true".
func TestLoad_DarkFeaturesDefaultOff(t *testing.T) {
	t.Setenv("CORS_ORIGINS", "https://app.test")
	for _, env := range featureEnv {
		t.Setenv(env, "")
	}
	flags := Load().Features()
	for _, feature := range features.All() {
		if flags.Enabled(context.Background(), feature) != defaultOn[feature] {
			t.Errorf("%s is %v with nothing set", feature, !defaultOn[feature])
		}
	}
}

// featureNeeds is the one other flag a dark feature is off without (TestDarkFeatures_CanaryNeedsBlueGreenAndNoCreditBurn).
var featureNeeds = map[features.Feature]features.Feature{features.AppCanary: features.AppBlueGreen}

func TestLoad_EachDarkFeatureIsTurnedOnByItsOwnVariable(t *testing.T) {
	t.Setenv("CORS_ORIGINS", "https://app.test")
	for feature, env := range featureEnv {
		t.Run(string(feature), func(t *testing.T) {
			for _, other := range featureEnv {
				t.Setenv(other, "")
			}
			if defaultOn[feature] {
				t.Skip("on without its variable")
			}
			t.Setenv(env, "true")
			if feature == features.HostMetrics {
				t.Setenv("PROVISIONER_MODE", "docker")
			}
			needed := featureNeeds[feature]
			if needed != "" {
				t.Setenv(featureEnv[needed], "true")
			}
			flags := Load().Features()
			for _, each := range features.All() {
				if got := flags.Enabled(context.Background(), each); got != (each == feature || each == needed || defaultOn[each]) {
					t.Errorf("%s=true: %s enabled=%v", env, each, got)
				}
			}
			t.Setenv(env, "yes")
			if !defaultOn[feature] && Load().Features().Enabled(context.Background(), feature) {
				t.Errorf("%s=yes: only the exact value \"true\" turns a dark feature on", env)
			}
		})
	}
}

// Every declared feature has a variable that turns it on.
func TestDarkFeatures_EveryDeclaredFeatureHasAVariable(t *testing.T) {
	for _, feature := range features.All() {
		if featureEnv[feature] == "" {
			t.Errorf("feature %s has no environment variable", feature)
		}
	}
	if len(featureEnv) != len(features.All()) {
		t.Errorf("%d variables for %d declared features", len(featureEnv), len(features.All()))
	}
}

// EXC-657: the chart sets this exact name from features.metricsEndpoint.
func TestDarkFeatures_MetricsEndpointVariable(t *testing.T) {
	if got := featureEnv[features.MetricsEndpoint]; got != "FEATURE_METRICSENDPOINT" {
		t.Errorf("metrics endpoint variable = %q", got)
	}
}

// EXC-658: the chart sets this exact name from features.logDrains.
func TestDarkFeatures_LogDrainsVariable(t *testing.T) {
	if got := featureEnv[features.LogDrains]; got != "FEATURE_LOGDRAINS" {
		t.Errorf("log drains variable = %q", got)
	}
}

// EXC-662: the chart and the single-host compose file set this exact name.
func TestDarkFeatures_AuthOAuthVariable(t *testing.T) {
	if got := featureEnv[features.AuthOAuth]; got != "FEATURE_AUTHOAUTH" {
		t.Errorf("auth oauth variable = %q", got)
	}
}

// EXC-662: the chart and the single-host compose file set this exact name.
func TestDarkFeatures_AuthOTPVariable(t *testing.T) {
	if got := featureEnv[features.AuthOTP]; got != "FEATURE_AUTHOTP" {
		t.Errorf("auth otp variable = %q", got)
	}
}

// EXC-662: the chart and the single-host compose file set this exact name.
func TestDarkFeatures_AuthUserVariable(t *testing.T) {
	if got := featureEnv[features.AuthUser]; got != "FEATURE_AUTHUSER" {
		t.Errorf("auth user variable = %q", got)
	}
}

// EXC-670: the single-host compose file sets this exact name; Kubernetes ignores it.
func TestDarkFeatures_HostMetricsIsOnOnlyOnASingleHost(t *testing.T) {
	if got := featureEnv[features.HostMetrics]; got != "FEATURE_HOSTMETRICS" {
		t.Errorf("host metrics variable = %q", got)
	}
	on := AppConfig{AppTmpPercent: 25, DarkFeatures: []features.Feature{features.HostMetrics}}
	for mode, want := range map[string]bool{"docker": true, "kubernetes": false, "": false} {
		on.ProvisionerMode = mode
		flags := on.Features()
		if flags.Enabled(context.Background(), features.HostMetrics) != want {
			t.Errorf("mode %q: hostmetrics=%v", mode, flags.Enabled(context.Background(), features.HostMetrics))
		}
	}
}

// EXC-662: the chart and the single-host compose file set this exact name.
func TestDarkFeatures_AuthHooksVariable(t *testing.T) {
	if got := featureEnv[features.AuthHooks]; got != "FEATURE_AUTHHOOKS" {
		t.Errorf("auth hooks variable = %q", got)
	}
}

// EXC-662: the chart and the single-host compose file set this exact name.
func TestDarkFeatures_AuthMFAVariable(t *testing.T) {
	if got := featureEnv[features.AuthMFA]; got != "FEATURE_AUTHMFA" {
		t.Errorf("auth mfa variable = %q", got)
	}
}

// EXC-667: the chart and single-host compose set this exact name.
func TestDarkFeatures_DBCopyVariable(t *testing.T) {
	if got := featureEnv[features.DBCopy]; got != "FEATURE_DBCOPY" {
		t.Errorf("dbcopy variable = %q, want FEATURE_DBCOPY", got)
	}
}

// EXC-668: the chart sets this exact name from features.majorUpgrade.
func TestDarkFeatures_MajorUpgradeVariable(t *testing.T) {
	if got := featureEnv[features.MajorUpgrade]; got != "FEATURE_MAJORUPGRADE" {
		t.Fatalf("major upgrade variable = %q, want FEATURE_MAJORUPGRADE", got)
	}
}

// EXC-669: the chart and the single-host compose file set this exact name.
func TestDarkFeatures_TemplateCatalogVariable(t *testing.T) {
	if got := featureEnv[features.TemplateCatalog]; got != "FEATURE_TEMPLATECATALOG" {
		t.Errorf("template catalog variable = %q", got)
	}
}

// EXC-926: the chart and the single-host compose file set this exact name; off unless set.
func TestDarkFeatures_TunnelTemplateVariable(t *testing.T) {
	if got := featureEnv[features.TunnelTemplate]; got != "FEATURE_TUNNELTEMPLATE" {
		t.Errorf("tunnel template variable = %q", got)
	}
	if defaultOn[features.TunnelTemplate] {
		t.Error("the tunnel template ships off")
	}
}

// EXC-672: host logs need the single host's bundled Loki; Kubernetes has its own.
func TestHostLogsAvailable_NeedsASingleHostAndItsLoki(t *testing.T) {
	for _, tc := range []struct {
		mode, loki string
		want       bool
	}{
		{"docker", "http://loki:3100", true},
		{"docker", "", false},
		{"kubernetes", "http://loki:3100", false},
		{"", "http://loki:3100", false},
	} {
		cfg := AppConfig{ProvisionerMode: tc.mode, HostLogs: HostLogs{LokiURL: tc.loki}}
		if got := cfg.HostLogsAvailable(); got != tc.want {
			t.Errorf("mode %q, loki %q: available=%v, want %v", tc.mode, tc.loki, got, tc.want)
		}
	}
}

// EXC-902: the removed flags have no variable and no default any more; setting one changes nothing.
func TestDarkFeatures_RetiredFlagsHaveNoVariable(t *testing.T) {
	retired := map[string]bool{}
	for _, name := range features.Retired {
		retired["FEATURE_"+strings.ToUpper(name)] = true
	}
	for feature, env := range featureEnv {
		if retired[env] {
			t.Errorf("%s still maps %s, a retired flag", feature, env)
		}
	}
	t.Setenv("CORS_ORIGINS", "https://app.test")
	for env := range retired {
		t.Setenv(env, "")
	}
	before := Load().DarkFeatures
	for env := range retired {
		t.Setenv(env, "false")
	}
	if after := Load().DarkFeatures; !slices.Equal(before, after) {
		t.Errorf("a retired variable changed the flags: %v then %v", before, after)
	}
}

// EXC-671: the single-host compose file passes this exact name through.
func TestDarkFeatures_SingleHostBuildsVariable(t *testing.T) {
	if got := featureEnv[features.SingleHostBuilds]; got != "FEATURE_SINGLEHOSTBUILDS" {
		t.Errorf("single-host builds variable = %q", got)
	}
}

func TestLoad_SignupsPerHour(t *testing.T) {
	t.Setenv("CORS_ORIGINS", "https://app.test")
	if got := Load().SignupsPerHour; got != 10 {
		t.Errorf("default = %d, want 10", got)
	}
	t.Setenv("SIGNUPS_PER_NETWORK_PER_HOUR", "3")
	if got := Load().SignupsPerHour; got != 3 {
		t.Errorf("SIGNUPS_PER_NETWORK_PER_HOUR=3: %d", got)
	}
}

func TestLoad_WALArchiveAlertThreshold(t *testing.T) {
	t.Setenv("CORS_ORIGINS", "https://app.test")
	t.Setenv("EXCALIBASE_WAL_ARCHIVE_ALERT_AFTER", "")
	if got := Load().WALArchiveAlertAfter; got != 30*time.Minute {
		t.Errorf("default = %v, want 30m", got)
	}
	t.Setenv("EXCALIBASE_WAL_ARCHIVE_ALERT_AFTER", "45m")
	if got := Load().WALArchiveAlertAfter; got != 45*time.Minute {
		t.Errorf("configured = %v, want 45m", got)
	}
}

func TestLoad_RoleCertAlertThreshold(t *testing.T) {
	t.Setenv("CORS_ORIGINS", "https://app.test")
	t.Setenv("EXCALIBASE_ROLE_CERT_ALERT_AFTER", "")
	t.Setenv("EXCALIBASE_WAL_ARCHIVE_ALERT_AFTER", "5m")
	if got := Load().RoleCertAlertAfter; got != 30*time.Minute {
		t.Errorf("default = %v, want 30m, whatever the WAL threshold is", got)
	}
	t.Setenv("EXCALIBASE_ROLE_CERT_ALERT_AFTER", "2h")
	if got := Load().RoleCertAlertAfter; got != 2*time.Hour {
		t.Errorf("configured = %v, want 2h", got)
	}
}

func TestLoad_BackupRecordSyncPace(t *testing.T) {
	t.Setenv("CORS_ORIGINS", "https://app.test")
	t.Setenv("EXCALIBASE_BACKUP_RECORD_SYNC_INTERVAL", "")
	t.Setenv("EXCALIBASE_BACKUP_RECORD_SYNC_LOOKBACK", "")
	got := Load()
	if got.BackupRecordSyncInterval != 10*time.Minute || got.BackupRecordSyncLookback != 72*time.Hour {
		t.Errorf("defaults = %v / %v, want 10m / 72h", got.BackupRecordSyncInterval, got.BackupRecordSyncLookback)
	}
	t.Setenv("EXCALIBASE_BACKUP_RECORD_SYNC_INTERVAL", "2m")
	t.Setenv("EXCALIBASE_BACKUP_RECORD_SYNC_LOOKBACK", "24h")
	got = Load()
	if got.BackupRecordSyncInterval != 2*time.Minute || got.BackupRecordSyncLookback != 24*time.Hour {
		t.Errorf("configured = %v / %v, want 2m / 24h", got.BackupRecordSyncInterval, got.BackupRecordSyncLookback)
	}
}

// EXC-751: the chart sets this exact name; the feature is off unless switched on
// and never available on a single host, which has no operator to roll a database.
func TestDarkFeatures_MaintenanceUpdatesAreKubernetesOnlyAndOffByDefault(t *testing.T) {
	if got := featureEnv[features.MaintenanceUpdates]; got != "FEATURE_MAINTENANCEUPDATES" {
		t.Fatalf("variable = %q", got)
	}
	t.Setenv("FEATURE_MAINTENANCEUPDATES", "")
	if slices.Contains(loadDarkFeatures(), features.MaintenanceUpdates) {
		t.Fatal("on without being switched on")
	}
	t.Setenv("FEATURE_MAINTENANCEUPDATES", "true")
	cfg := AppConfig{DarkFeatures: loadDarkFeatures(), ProvisionerMode: "k8s"}
	if !cfg.Features().Enabled(context.Background(), features.MaintenanceUpdates) {
		t.Fatal("not on in Kubernetes mode when switched on")
	}
	cfg.ProvisionerMode = "docker"
	if cfg.Features().Enabled(context.Background(), features.MaintenanceUpdates) {
		t.Fatal("on for a single host")
	}
}

// The crash-loop guard reads container restarts from the Kubernetes API; Docker and Podman have no
// source for it, so on a single host the switch would be on and do nothing. It is refused there.
func TestDarkFeatures_CrashLoopGuardIsKubernetesOnly(t *testing.T) {
	t.Setenv("FEATURE_CRASHLOOPGUARD", "true")
	cfg := AppConfig{DarkFeatures: loadDarkFeatures(), ProvisionerMode: "k8s"}
	if !cfg.Features().Enabled(context.Background(), features.CrashLoopGuard) {
		t.Fatal("not on in Kubernetes mode when switched on")
	}
	cfg.ProvisionerMode = "docker"
	if cfg.Features().Enabled(context.Background(), features.CrashLoopGuard) {
		t.Fatal("on for a single host, where nothing can feed it")
	}
}

// EXC-762: the chart and the single-host compose file set this exact name, and
// the retry of a failed project ships dark.
func TestDarkFeatures_FailedRetryVariable(t *testing.T) {
	if got := featureEnv[features.FailedRetry]; got != "FEATURE_FAILEDRETRY" {
		t.Fatalf("failed retry variable = %q, want FEATURE_FAILEDRETRY", got)
	}
	if defaultOn[features.FailedRetry] {
		t.Fatal("failedretry must ship off")
	}
}

// A preview runs on a network of its own on a single host (phase 7), so the switch means the same there as on Kubernetes.
func TestDarkFeatures_AppPreviewsAreOnWhereverTheFlagIs(t *testing.T) {
	on := []features.Feature{features.AppPreviews}
	for _, mode := range []string{"k8s", "docker"} {
		if !(AppConfig{ProvisionerMode: mode, DarkFeatures: on}).Features().Enabled(context.Background(), features.AppPreviews) {
			t.Fatalf("previews are off in %s mode with the flag on", mode)
		}
		if (AppConfig{ProvisionerMode: mode}).Features().Enabled(context.Background(), features.AppPreviews) {
			t.Fatalf("previews are on in %s mode without the flag", mode)
		}
	}
}
