package service

import (
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// withArchiveTimeoutGuard gives the tier its built-in upload interval, which
// the tier_configs table has no column for (EXC-784).
//
// The connection limit is the same: the table has no column for it (bug 56), so
// a stored row takes the built-in plan's.
func withArchiveTimeoutGuard(tier domain.TierType, tc config.TierConfig) config.TierConfig {
	tc.ArchiveTimeout = ""
	tc.MaxConnections = 0
	if builtin, err := config.GetTierConfig(tier); err == nil {
		tc.ArchiveTimeout = builtin.ArchiveTimeout
		tc.MaxConnections = builtin.MaxConnections
	}
	return tc
}
