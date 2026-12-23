package config

import "time"

// defaultMigrationBackgroundTimeout is service.MigrationBackgroundTimeout: a pinned test keeps the two the same.
const defaultMigrationBackgroundTimeout = 15 * time.Minute
