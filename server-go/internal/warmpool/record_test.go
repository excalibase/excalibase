package warmpool

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

type memAudit struct {
	entries []*domain.AuditEntry
	err     error
}

func (m *memAudit) LogAudit(_ context.Context, entry *domain.AuditEntry) error {
	m.entries = append(m.entries, entry)
	return m.err
}

type memMetrics struct{ steps []string }

func (m *memMetrics) ObserveWarmPoolStep(action string, ok bool, _ time.Duration) {
	outcome := "ok"
	if !ok {
		outcome = "failed"
	}
	m.steps = append(m.steps, action+" "+outcome)
}

func TestAuditRecorderWritesEverySleepAndWake(t *testing.T) {
	audit, metrics := &memAudit{}, &memMetrics{}
	at := time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC)
	recorder := NewAuditRecorder(audit, metrics, func() time.Time { return at })
	recorder.Step(context.Background(), StepRecord{Action: ActionWake, DB: testDatabase(), Token: 9, Took: 450 * time.Millisecond})
	recorder.Step(context.Background(), StepRecord{Action: ActionSleepWarm, DB: testDatabase(), Token: 10, Err: errors.New("postgres did not stop")})
	if len(audit.entries) != 2 {
		t.Fatalf("entries %+v", audit.entries)
	}
	wake := audit.entries[0]
	if wake.UserID != AuditActor || wake.Action != "database.wake" || wake.ProjectID != "abc" || wake.ResourceID != "abc" || !wake.Timestamp.Equal(at) {
		t.Fatalf("entry %+v", wake)
	}
	var details map[string]any
	if err := json.Unmarshal([]byte(audit.entries[1].Details), &details); err != nil {
		t.Fatal(err)
	}
	if details["outcome"] != "failed" || details["error"] != "postgres did not stop" || details["disk"] != testDatabase().Disk().Key() {
		t.Fatalf("details %v", details)
	}
	if len(metrics.steps) != 2 || metrics.steps[0] != "wake ok" || metrics.steps[1] != "sleep-warm failed" {
		t.Fatalf("metrics %v", metrics.steps)
	}
}

// An audit store that is down does not undo or fail what already happened.
func TestAuditRecorderSurvivesAFailedAuditWrite(t *testing.T) {
	recorder := NewAuditRecorder(&memAudit{err: errors.New("store down")}, nil, nil)
	recorder.Step(context.Background(), StepRecord{Action: ActionCool, DB: testDatabase()})
}
