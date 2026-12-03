package fakestore

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// RetryLedger is an in-memory RetryAttemptStore and ProjectAuditStore. Two
// services given the same ledger share it, as two replicas share a database.
type RetryLedger struct {
	mu       sync.Mutex
	attempts map[string][]time.Time
	audit    []storage.ProjectAuditEntry
}

func NewRetryLedger() *RetryLedger {
	return &RetryLedger{attempts: map[string][]time.Time{}}
}

func (l *RetryLedger) RecordRetryAttempt(_ context.Context, projectID string, at time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.attempts[projectID] = append(l.attempts[projectID], at)
	return nil
}

func (l *RetryLedger) RetryAttemptsSince(_ context.Context, projectID string, since time.Time) ([]time.Time, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var inWindow []time.Time
	for _, at := range l.attempts[projectID] {
		if !at.Before(since) {
			inWindow = append(inWindow, at)
		}
	}
	sort.Slice(inWindow, func(i, j int) bool { return inWindow[i].After(inWindow[j]) })
	return inWindow, nil
}

func (l *RetryLedger) AppendProjectAudit(_ context.Context, entry storage.ProjectAuditEntry) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.audit = append(l.audit, entry)
	return nil
}

func (l *RetryLedger) ProjectAudit(_ context.Context, projectID string) ([]storage.ProjectAuditEntry, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var entries []storage.ProjectAuditEntry
	for _, entry := range l.audit {
		if entry.ProjectID == projectID {
			entries = append(entries, entry)
		}
	}
	return entries, nil
}
