package accountdelete

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

type recordingAuditLog struct{ entries []*domain.AuditEntry }

func (r *recordingAuditLog) LogAudit(_ context.Context, entry *domain.AuditEntry) error {
	r.entries = append(r.entries, entry)
	return nil
}

func TestAuditLog_WritesOneRowPerAction(t *testing.T) {
	log := &recordingAuditLog{}
	NewAuditLog(log).Audit(context.Background(), AuditRequested, testAdmin, testUser, map[string]any{"keysRevoked": 2})
	if len(log.entries) != 1 {
		t.Fatalf("entries %v", log.entries)
	}
	entry := log.entries[0]
	if entry.Action != AuditRequested || entry.UserID != testAdmin || entry.Resource != AuditResource || entry.ResourceID != testUser || entry.Timestamp == nil {
		t.Fatalf("entry %+v", entry)
	}
	var details map[string]any
	if err := json.Unmarshal([]byte(entry.Details), &details); err != nil || details["keysRevoked"] != float64(2) {
		t.Fatalf("details %q %v", entry.Details, err)
	}
}
