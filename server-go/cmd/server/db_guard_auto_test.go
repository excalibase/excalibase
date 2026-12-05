package main

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func autoBanConfig(mode string, on ...features.Feature) config.AppConfig {
	return config.AppConfig{ProvisionerMode: mode, DarkFeatures: on, LokiURL: "http://loki"}
}

func TestAutoBan_WantedOnlyOnKubernetesWithBothFlagsAndABanStore(t *testing.T) {
	both := []features.Feature{features.DBGuard, features.DBGuardAuto}
	cases := map[string]struct {
		cfg   config.AppConfig
		store storage.PlatformStore
		want  bool
	}{
		"both flags, k8s, bans store": {autoBanConfig("k8s", both...), bansCapableStore{}, true},
		"auto flag off":               {autoBanConfig("k8s", features.DBGuard), bansCapableStore{}, false},
		"guard flag off":              {autoBanConfig("k8s", features.DBGuardAuto), bansCapableStore{}, false},
		"no flag":                     {autoBanConfig("k8s"), bansCapableStore{}, false},
		"single host":                 {autoBanConfig("docker", both...), bansCapableStore{}, false},
		"no store":                    {autoBanConfig("k8s", both...), nil, false},
		"no Loki to read":             {config.AppConfig{ProvisionerMode: "k8s", DarkFeatures: both}, bansCapableStore{}, false},
	}
	for name, tc := range cases {
		if got := autoBanWanted(tc.cfg, tc.store); got != tc.want {
			t.Errorf("%s: wanted = %v, want %v", name, got, tc.want)
		}
	}
}

func TestAutoBan_StartsNothingWhenNotWanted(t *testing.T) {
	stop := startAutoBan(autoBanConfig("k8s"), bansCapableStore{}, nil)
	if stop == nil {
		t.Fatal("a stop function always comes back")
	}
	stop()
}

func TestBootRefusesTheAutomaticDetectorWithoutWhatItNeeds(t *testing.T) {
	on := []features.Feature{features.DBGuardAuto}
	if err := bootPolicyError(config.AppConfig{ProvisionerMode: "k8s", DarkFeatures: on, DBEdgeDatapath: "cilium"}, nil); err == nil {
		t.Error("the boot went on with the detector on and the blocked-address flag off")
	}
}
