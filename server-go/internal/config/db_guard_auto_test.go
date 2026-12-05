package config

import (
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/features"
)

func loadAuto(t *testing.T, env map[string]string) DBGuardAuto {
	t.Helper()
	t.Setenv("CORS_ORIGINS", "https://app.test")
	for key, value := range env {
		t.Setenv(key, value)
	}
	return Load().DBGuardAuto
}

func TestDBGuardAuto_DefaultsAreTheAgreedStart(t *testing.T) {
	settings, err := loadAuto(t, nil).Settings()
	if err != nil {
		t.Fatalf("defaults refused: %v", err)
	}
	want := DBGuardAutoSettings{
		Interval: time.Minute, Window: 5 * time.Minute, LoginThreshold: 20, ConnThreshold: 600,
		BanHours: 1, RepeatBanHours: 24, MaxPerTick: 10, DryRun: true, ConnEnforce: false,
	}
	if settings.Interval != want.Interval || settings.Window != want.Window || settings.LoginThreshold != want.LoginThreshold ||
		settings.ConnThreshold != want.ConnThreshold || settings.BanHours != want.BanHours ||
		settings.RepeatBanHours != want.RepeatBanHours || settings.MaxPerTick != want.MaxPerTick || settings.DryRun != want.DryRun || settings.ConnEnforce != want.ConnEnforce {
		t.Fatalf("defaults = %+v, want %+v", settings, want)
	}
	if len(settings.Protected) != 0 {
		t.Fatalf("no protected range is set by default, got %v", settings.Protected)
	}
}

func TestDBGuardAuto_ReadsItsVariables(t *testing.T) {
	settings, err := loadAuto(t, map[string]string{
		"DB_GUARD_AUTO_INTERVAL": "30s", "DB_GUARD_AUTO_WINDOW": "10m", "DB_GUARD_AUTO_LOGIN_THRESHOLD": "7",
		"DB_GUARD_AUTO_CONN_THRESHOLD": "90", "DB_GUARD_AUTO_BAN_HOURS": "2", "DB_GUARD_AUTO_REPEAT_BAN_HOURS": "48",
		"DB_GUARD_AUTO_MAX_PER_TICK": "3", "DB_GUARD_AUTO_DRY_RUN": "false", "DB_GUARD_AUTO_CONN_ENFORCE": "true",
		"DB_GUARD_AUTO_PROTECTED_RANGES": " 198.51.100.0/24 , 2001:db8::/32 ",
	}).Settings()
	if err != nil {
		t.Fatal(err)
	}
	if settings.Interval != 30*time.Second || settings.Window != 10*time.Minute || settings.LoginThreshold != 7 ||
		settings.ConnThreshold != 90 || settings.BanHours != 2 || settings.RepeatBanHours != 48 || settings.MaxPerTick != 3 || settings.DryRun || !settings.ConnEnforce {
		t.Fatalf("settings = %+v", settings)
	}
	if len(settings.Protected) != 2 {
		t.Fatalf("protected = %v", settings.Protected)
	}
}

func TestDBGuardAuto_RefusesWhatCannotWork(t *testing.T) {
	bad := map[string]map[string]string{
		"DB_GUARD_AUTO_INTERVAL":         {"DB_GUARD_AUTO_INTERVAL": "1s"},
		"DB_GUARD_AUTO_WINDOW":           {"DB_GUARD_AUTO_WINDOW": "30s"},
		"window not whole seconds":       {"DB_GUARD_AUTO_WINDOW": "90500ms"},
		"window text":                    {"DB_GUARD_AUTO_WINDOW": "soon"},
		"DB_GUARD_AUTO_LOGIN_THRESHOLD":  {"DB_GUARD_AUTO_LOGIN_THRESHOLD": "0"},
		"login threshold text":           {"DB_GUARD_AUTO_LOGIN_THRESHOLD": "many"},
		"DB_GUARD_AUTO_CONN_THRESHOLD":   {"DB_GUARD_AUTO_CONN_THRESHOLD": "-1"},
		"DB_GUARD_AUTO_BAN_HOURS":        {"DB_GUARD_AUTO_BAN_HOURS": "0"},
		"ban hours over a month":         {"DB_GUARD_AUTO_BAN_HOURS": "721"},
		"DB_GUARD_AUTO_REPEAT_BAN_HOURS": {"DB_GUARD_AUTO_BAN_HOURS": "5", "DB_GUARD_AUTO_REPEAT_BAN_HOURS": "4"},
		"DB_GUARD_AUTO_MAX_PER_TICK":     {"DB_GUARD_AUTO_MAX_PER_TICK": "101"},
		"DB_GUARD_AUTO_DRY_RUN":          {"DB_GUARD_AUTO_DRY_RUN": "maybe"},
		"DB_GUARD_AUTO_CONN_ENFORCE":     {"DB_GUARD_AUTO_CONN_ENFORCE": "sometimes"},
		"DB_GUARD_AUTO_PROTECTED_RANGES": {"DB_GUARD_AUTO_PROTECTED_RANGES": "not-a-cidr"},
		"empty protected entry":          {"DB_GUARD_AUTO_PROTECTED_RANGES": "198.51.100.0/24,,"},
	}
	for name, env := range bad {
		t.Run(name, func(t *testing.T) {
			if _, err := loadAuto(t, env).Settings(); err == nil {
				t.Error("accepted")
			}
		})
	}
}

func TestDBGuardAuto_TheErrorNamesTheVariable(t *testing.T) {
	_, err := loadAuto(t, map[string]string{"DB_GUARD_AUTO_WINDOW": "30s"}).Settings()
	if err == nil || !strings.Contains(err.Error(), "DB_GUARD_AUTO_WINDOW") {
		t.Errorf("the error must name the variable, got %v", err)
	}
}

func TestDBGuardAuto_RefusesToStartWithoutWhatItReads(t *testing.T) {
	auto := []features.Feature{features.DBGuardAuto}
	both := []features.Feature{features.DBGuard, features.DBGuardAuto}
	tests := map[string]struct {
		cfg     AppConfig
		wantErr string
	}{
		"auto on, guard off":    {AppConfig{ProvisionerMode: "k8s", DarkFeatures: auto, DBEdgeDatapath: "cilium", LokiURL: "http://loki"}, "FEATURE_DBGUARD"},
		"auto on, no Loki":      {AppConfig{ProvisionerMode: "k8s", DarkFeatures: both, DBEdgeDatapath: "cilium"}, "LOKI_URL"},
		"auto on, all present":  {AppConfig{ProvisionerMode: "k8s", DarkFeatures: both, DBEdgeDatapath: "cilium", LokiURL: "http://loki"}, ""},
		"auto off, nothing set": {AppConfig{ProvisionerMode: "k8s"}, ""},
		"single host":           {AppConfig{ProvisionerMode: "docker", DarkFeatures: both}, ""},
	}
	for name, tc := range tests {
		err := tc.cfg.CheckDBGuardAuto()
		switch {
		case tc.wantErr == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
			t.Errorf("%s: err = %v, want it to name %s", name, err, tc.wantErr)
		}
	}
}
