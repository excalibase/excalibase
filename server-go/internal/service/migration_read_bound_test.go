package service

import (
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/projectdb"
)

// The read bound of a tenant connection must outlast the longest run, also when the operator raised the limit.
func TestMigrationReadBoundOutlastsTheLongestRun(t *testing.T) {
	svc := NewMigrationService(nil, nil, nil)
	if got := svc.readBound(); got != projectdb.MigrationIOTimeout {
		t.Fatalf("default limit: read bound %s, want %s", got, projectdb.MigrationIOTimeout)
	}
	svc.WithBackgroundTimeout(2 * time.Hour)
	if got := svc.readBound(); got <= 2*time.Hour+svc.runGrace {
		t.Fatalf("read bound %s does not outlast a 2 hour limit", got)
	}
}
