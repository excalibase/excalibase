package service

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func TestValidateNamesAnUnsupportedDatabaseType(t *testing.T) {
	for _, dbType := range []domain.DatabaseType{"ORACLE", "oracle", "DOCUMENTDB", "postgresql"} {
		req := provisionRequest("17")
		req.DBType = dbType
		err := validateProvisioningRequest(req)
		if err == nil {
			t.Fatalf("databaseType %q: expected a refusal", dbType)
		}
		want := `databaseType "` + string(dbType) + `" is not supported (supported: POSTGRESQL, MYSQL)`
		if err.Error() != want {
			t.Errorf("databaseType %q: got %q, want %q", dbType, err, want)
		}
	}
}

func TestValidateKeepsTodaysAnswersForTheKnownDatabaseTypes(t *testing.T) {
	for _, dbType := range []domain.DatabaseType{"", domain.PostgreSQL} {
		req := provisionRequest("")
		req.DBType = dbType
		err := validateProvisioningRequest(req)
		if err == nil || !strings.Contains(err.Error(), "postgresVersion is required") {
			t.Errorf("databaseType %q: want the postgres version answer, got %v", dbType, err)
		}
		req.PostgresVersion = "17"
		if err := validateProvisioningRequest(req); err != nil {
			t.Errorf("databaseType %q: a valid request must pass, got %v", dbType, err)
		}
	}
	mysql := provisionRequest("")
	mysql.DBType = domain.MySQL
	if err := validateProvisioningRequest(mysql); err != nil && strings.Contains(err.Error(), "databaseType") {
		t.Errorf("MYSQL must not get the databaseType answer, got %v", err)
	}
}
