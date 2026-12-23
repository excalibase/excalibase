package importrun

import (
	"context"
	"slices"
	"sync"
	"time"
)

// MemoryStore keeps runs in this process: for tests and a handler with no platform database.
type MemoryStore struct {
	mu   sync.Mutex
	runs []Run
}

func NewMemoryStore() *MemoryStore { return &MemoryStore{} }

func (s *MemoryStore) Insert(_ context.Context, run Run) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runs = append(s.runs, run)
	return nil
}

func (s *MemoryStore) all() []Run {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.runs)
}

func (s *MemoryStore) Get(_ context.Context, projectID, id string) (*Run, error) {
	for _, run := range s.all() {
		if run.ProjectID == projectID && run.ID == id {
			return &run, nil
		}
	}
	return nil, nil
}

func (s *MemoryStore) Recent(_ context.Context, projectID string, limit int) ([]Run, error) {
	recent := []Run{}
	all := s.all()
	for i := len(all) - 1; i >= 0 && len(recent) < limit; i-- {
		if all[i].ProjectID == projectID {
			recent = append(recent, all[i])
		}
	}
	return recent, nil
}

func (s *MemoryStore) Running(context.Context) ([]Run, error) {
	return slices.DeleteFunc(s.all(), func(r Run) bool { return r.Status != Running }), nil
}

// update changes the RUNNING run the match accepts.
func (s *MemoryStore) update(projectID, id string, change func(*Run) bool) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.runs {
		if run := &s.runs[i]; run.ProjectID == projectID && run.ID == id && run.Status == Running {
			return change(run), nil
		}
	}
	return false, nil
}

func (s *MemoryStore) SetTx(_ context.Context, projectID, id, txID string) (bool, error) {
	return s.update(projectID, id, func(r *Run) bool { r.TxID = txID; return true })
}

func (s *MemoryStore) MarkAccepted(_ context.Context, projectID, id string) (bool, error) {
	return s.update(projectID, id, func(r *Run) bool { r.Accepted = true; return true })
}

func (s *MemoryStore) MarkChecking(_ context.Context, projectID, id string) (bool, error) {
	return s.update(projectID, id, func(r *Run) bool { r.Accepted, r.Checking = true, true; return true })
}

func (s *MemoryStore) Unsettled(_ context.Context, projectID, schema, table string) (bool, error) {
	return slices.ContainsFunc(s.all(), func(r Run) bool {
		return r.Status == Running && r.ProjectID == projectID && r.Schema == schema && r.Table == table
	}), nil
}

func (s *MemoryStore) Heartbeat(_ context.Context, projectID, id string, at time.Time) (bool, error) {
	return s.update(projectID, id, func(r *Run) bool { r.HeartbeatAt = stamp(at); return true })
}

func (s *MemoryStore) Settle(_ context.Context, final Run) (bool, error) {
	return s.update(final.ProjectID, final.ID, func(r *Run) bool {
		if r.TxID != final.TxID {
			return false
		}
		*r = final
		return true
	})
}
