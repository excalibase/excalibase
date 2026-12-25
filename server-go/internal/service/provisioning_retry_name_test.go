package service

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1185: a retry builds the database under the name its row holds, not the default another database may have.
func TestARetryKeepsTheDatabaseName(t *testing.T) {
	req := retryRequest(&domain.DatabaseInstance{DBType: domain.PostgreSQL, DatabaseName: "ledger"}, "")
	if req.DatabaseName != "ledger" {
		t.Fatalf("databaseName %q, want ledger", req.DatabaseName)
	}
}
