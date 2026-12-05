package postgres

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// The query spells the action out, as one plain literal; the detector writes the domain's.
func TestAutoBannedSinceSQL_NamesTheActionTheDetectorWrites(t *testing.T) {
	if !strings.Contains(autoBannedSinceSQL, "'"+domain.AuditActionDBBanAuto+"'") {
		t.Fatalf("the query and the audit action drifted apart: %s", autoBannedSinceSQL)
	}
}
