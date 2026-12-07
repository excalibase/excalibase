package config

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/excalibase/provisioning-poc/internal/features"
)

const singleHostCompose = "../../../deploy/single-host/compose.yaml"

// k8sOnlyFeatures are the switches a single host cannot use; availableHere refuses them there.
var k8sOnlyFeatures = map[features.Feature]bool{features.MaintenanceUpdates: true, features.CrashLoopGuard: true, features.AppPreviews: true, features.AppBlueGreen: true, features.SSHBastion: true}

// Every flag the server reads must be settable from the single-host env file, and a security
// guard that is on by default must default to on there too, so Docker and Podman installs
// get what Kubernetes installs get.
func TestSingleHostComposeSetsEveryFeatureFlag(t *testing.T) {
	raw, err := os.ReadFile(filepath.FromSlash(singleHostCompose))
	if err != nil {
		t.Fatal(err)
	}
	var compose struct {
		Services map[string]struct {
			Environment map[string]string `json:"environment"`
		} `json:"services"`
	}
	if err := yaml.Unmarshal(raw, &compose); err != nil {
		t.Fatal(err)
	}
	environment := compose.Services["provisioning"].Environment
	for _, feature := range features.All() {
		if k8sOnlyFeatures[feature] {
			continue
		}
		name := featureEnv[feature]
		want := fmt.Sprintf("${%s:-%t}", name, defaultOn[feature])
		if got, set := environment[name]; !set {
			t.Errorf("compose.yaml never sets %s on provisioning, so a single host cannot turn %s on or off", name, feature)
		} else if got != want {
			t.Errorf("%s is %q, want %q", name, got, want)
		}
	}
}
