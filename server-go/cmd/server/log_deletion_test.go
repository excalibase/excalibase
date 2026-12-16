package main

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/logdelete"
)

type fakeLogDeletionStore struct{ queued []logdelete.Deletion }

func (f *fakeLogDeletionStore) EnqueueProjectLogDeletion(_ context.Context, d logdelete.Deletion) error {
	f.queued = append(f.queued, d)
	return nil
}
func (f *fakeLogDeletionStore) ClaimDueProjectLogDeletions(context.Context, time.Time, time.Duration, int) ([]logdelete.Deletion, error) {
	return nil, nil
}
func (f *fakeLogDeletionStore) SaveProjectLogDeletion(context.Context, logdelete.Deletion) error {
	return nil
}
func (f *fakeLogDeletionStore) LogAudit(context.Context, *domain.AuditEntry) error { return nil }

func TestLongestLogRetention(t *testing.T) {
	retention := config.LogRetention{Default: 168 * time.Hour, ByPlan: map[domain.TierType]time.Duration{domain.Free: 24 * time.Hour, domain.Enterprise: 720 * time.Hour}}
	if got := longestLogRetention(retention); got != 720*time.Hour {
		t.Errorf("longest = %v", got)
	}
	if got := longestLogRetention(config.LogRetention{}); got != 0 {
		t.Errorf("empty = %v", got)
	}
}
