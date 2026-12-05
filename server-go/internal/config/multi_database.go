package config

import (
	"context"
	"errors"

	"github.com/excalibase/provisioning-poc/internal/features"
)

// CheckMultiDatabase refuses to start with FEATURE_MULTI_DATABASE on while a second database has no
// namespace of its own (EXC-946 PR 3 builds it): admitting one now would leave it half built, in its
// project's namespace and outside the fence. PR 3 removes this check.
func (c AppConfig) CheckMultiDatabase() error {
	if !c.Features().Enabled(context.Background(), features.MultiDatabase) {
		return nil
	}
	return errors.New("FEATURE_MULTI_DATABASE cannot be turned on yet: a second database has no namespace of its own, so it would be built outside the fence")
}
