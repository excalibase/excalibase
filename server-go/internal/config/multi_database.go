package config

import (
	"context"
	"errors"

	"github.com/excalibase/provisioning-poc/internal/features"
)

// CheckMultiDatabase refuses FEATURE_MULTI_DATABASE on a single host (EXC-946). On Kubernetes each database
// of a project has a namespace of its own, fenced to the project's apps; a single host has no network per
// database yet (PR 4), so a second database there would share the project's network. PR 4 removes this check.
func (c AppConfig) CheckMultiDatabase() error {
	if c.ProvisionerMode != provisionerModeDocker || !c.Features().Enabled(context.Background(), features.MultiDatabase) {
		return nil
	}
	return errors.New("FEATURE_MULTI_DATABASE cannot be turned on for a single host yet: a second database would share its project's network")
}
