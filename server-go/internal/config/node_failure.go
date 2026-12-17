package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// DefaultNodeFailureTolerationSeconds is how long a pod stays on a node that is
// not ready or unreachable. Kubernetes' own 300s makes a node failure a five
// minute outage for whatever ran there. It matches nodeFailure.tolerationSeconds
// in the platform chart, which sets it for the platform's own pods.
const DefaultNodeFailureTolerationSeconds = 30

// envNodeFailureTolerationSeconds is the variable's whole number, the default when
// unset, and -1 when it is anything else, so Validate can name it.
func envNodeFailureTolerationSeconds(key string) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return DefaultNodeFailureTolerationSeconds
	}
	seconds, err := strconv.Atoi(raw)
	if err != nil || seconds < 0 {
		return -1
	}
	return seconds
}

// validateNodeFailureTolerationSeconds refuses a negative or unreadable value; 0 keeps the cluster's default.
func (c AppConfig) validateNodeFailureTolerationSeconds() error {
	if c.NodeFailureTolerationSeconds < 0 {
		return fmt.Errorf("NODE_FAILURE_TOLERATION_SECONDS must be a whole number of seconds, 0 or more, got %q", os.Getenv("NODE_FAILURE_TOLERATION_SECONDS"))
	}
	return nil
}
