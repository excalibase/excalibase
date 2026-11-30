package main

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
)

func TestMaintenanceUpdates_StartOnlyWhenOnAndOnKubernetes(t *testing.T) {
	on := []features.Feature{features.MaintenanceUpdates}
	cases := []struct {
		name string
		cfg  config.AppConfig
		want bool
	}{
		{"flag off", config.AppConfig{ProvisionerMode: "k8s"}, false},
		{"flag on, kubernetes", config.AppConfig{ProvisionerMode: "k8s", DarkFeatures: on}, true},
		{"flag on, single host", config.AppConfig{ProvisionerMode: "docker", DarkFeatures: on}, false},
	}
	for _, c := range cases {
		if got := maintenanceUpdatesWanted(c.cfg); got != c.want {
			t.Errorf("%s: wanted = %v, want %v", c.name, got, c.want)
		}
	}
}
