package config

import (
	"os"

	"github.com/excalibase/provisioning-poc/internal/features"
)

// featureEnv names the variable that turns each of the few flags on (EXC-554); the chart sets it from
// features.<name>. Only the flags listed in internal/features/allowed_flags.txt may exist.
var featureEnv = map[features.Feature]string{
	features.SuspensionEmails: "FEATURE_SUSPENSIONEMAILS",
	features.LimitedTrial:     "FEATURE_LIMITEDTRIAL",
	features.Credits:          "FEATURE_CREDITS",
	features.PlanBudget:       "FEATURE_PLANBUDGET",
	features.CreditBurn:       "FEATURE_CREDITBURN",
	features.FreeLimits:       "FEATURE_FREELIMITS",
	features.SSHBastion:       "FEATURE_SSHBASTION",
	features.Workflows:        "FEATURE_WORKFLOWS",
}

// loadDarkFeatures reads once at startup; only the exact value "true" turns a flag on.
func loadDarkFeatures() []features.Feature {
	var on []features.Feature
	for _, feature := range features.All() {
		value := os.Getenv(featureEnv[feature])
		if value == "true" {
			on = append(on, feature)
		}
	}
	return on
}

// Features is the flags feature code asks; nothing else reads DarkFeatures.
func (c AppConfig) Features() features.Flags {
	on := make([]features.Feature, 0, len(c.DarkFeatures))
	for _, feature := range c.DarkFeatures {
		if c.availableHere(feature) {
			on = append(on, feature)
		}
	}
	return features.NewStatic(on...)
}

func (c AppConfig) availableHere(feature features.Feature) bool {
	singleHost := c.ProvisionerMode == "docker"
	switch feature {
	case features.SSHBastion:
		// v1 ships no bastion on a single host: the host's own sshd and loopback ports already give ssh -L (EXC-966).
		return !singleHost
	default:
		return true
	}
}

// HostMetricsAvailable: host monitoring reads a Docker or Podman host, so it runs on a single host only.
func (c AppConfig) HostMetricsAvailable() bool { return c.ProvisionerMode == "docker" }

// CrashLoopGuardAvailable: the guard reads container restarts from the Kubernetes API, which Docker and
// Podman do not have, and it only has apps to watch where app hosting runs (EXC-839).
func (c AppConfig) CrashLoopGuardAvailable() bool {
	return c.ProvisionerMode != "docker" && c.AppHostingEnabled
}

// MaintenanceUpdatesAvailable: a single host runs the official image under a floating tag, with no operator to
// roll replicas or switch over a primary, so there is no rolling update to hand the change to (EXC-751).
func (c AppConfig) MaintenanceUpdatesAvailable() bool { return c.ProvisionerMode != "docker" }

// LogDrainsAvailable: drains are offered where something forwards them, which takes the forwarder's token
// (LOG_FORWARDER_TOKEN); on a single host they forward what host logs store, so they need it too.
func (c AppConfig) LogDrainsAvailable() bool {
	return c.LogForwarderToken != "" && (c.ProvisionerMode != "docker" || c.HostLogsAvailable())
}

// HostLogsAvailable is a single host's stored log search. It needs the bundled
// Loki, so it stays off until HOST_LOGS_LOKI_URL names one, and a Kubernetes
// install keeps its logs in the chart's Loki instead.
func (c AppConfig) HostLogsAvailable() bool {
	return c.ProvisionerMode == "docker" && c.HostLogs.LokiURL != ""
}
