package config

import "time"

// defaultDrainDelay is the pause between failing readiness and closing the
// listeners: long enough for kube-proxy and the edge to drop the endpoint.
func defaultDrainDelay(provisionerMode string) time.Duration {
	if provisionerMode == provisionerModeDocker {
		return 0
	}
	return 5 * time.Second
}
