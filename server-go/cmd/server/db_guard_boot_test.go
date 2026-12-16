package main

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
)

// EXC-946: on Kubernetes a second database has its own namespace, fenced to its project's apps; on a single
// host it sits on the shared tenant bridge like any database and joins only its own project's network. The
// flag may be on with either.
func TestBootTakesMultiDatabaseOnEveryHost(t *testing.T) {
	on := []features.Feature{}
	for _, mode := range []string{"k8s", "docker"} {
		if err := bootPolicyError(config.AppConfig{ProvisionerMode: mode, DarkFeatures: on}, nil); err != nil {
			t.Errorf("%s: FEATURE_MULTI_DATABASE was refused: %v", mode, err)
		}
	}
}
