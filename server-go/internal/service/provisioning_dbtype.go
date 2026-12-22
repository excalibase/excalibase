package service

import (
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// checkDatabaseType refuses an engine name the platform does not know before
// any other setting is read, so the answer names the real mistake. An empty
// value keeps its old meaning: the settings are read as a Postgres request.
func checkDatabaseType(dbType domain.DatabaseType) error {
	switch dbType {
	case "", domain.PostgreSQL, domain.MySQL:
		return nil
	}
	return fmt.Errorf("databaseType %q is not supported (supported: %s, %s)", string(dbType), domain.PostgreSQL, domain.MySQL)
}
