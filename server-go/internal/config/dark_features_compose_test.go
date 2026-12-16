package config

import (
	"github.com/excalibase/provisioning-poc/internal/features"
)

const singleHostCompose = "../../../deploy/single-host/compose.yaml"

// k8sOnlyFeatures are the switches a single host cannot use; availableHere refuses them there.
var k8sOnlyFeatures = map[features.Feature]bool{features.SSHBastion: true}
