package config

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/features"
)

// featureNeeds is the one other flag a dark feature is off without (TestDarkFeatures_CanaryNeedsBlueGreenAndNoCreditBurn).
var featureNeeds = map[features.Feature]features.Feature{}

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

// The Studio layout flag is gone: its variable is read by nothing, so setting it changes no flag.
func TestDarkFeatures_StudioLayoutVariableIsNotRead(t *testing.T) {
	for feature, env := range featureEnv {
		if env == "FEATURE_STUDIO_V2" {
			t.Errorf("%s still maps FEATURE_STUDIO_V2", feature)
		}
	}
	t.Setenv("CORS_ORIGINS", "https://app.test")
	t.Setenv("FEATURE_STUDIO_V2", "")
	before := Load().DarkFeatures
	t.Setenv("FEATURE_STUDIO_V2", "true")
	if after := Load().DarkFeatures; !slices.Equal(before, after) {
		t.Errorf("FEATURE_STUDIO_V2 changed the flags: %v then %v", before, after)
	}
}
