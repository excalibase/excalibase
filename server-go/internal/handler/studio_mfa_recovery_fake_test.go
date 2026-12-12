package handler

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

func (s *fakeMFAStore) ReplaceStudioRecoveryCodes(_ context.Context, id string, hashes []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.fail(); err != nil {
		return err
	}
	if m := s.factors[id]; m == nil || !m.Enrolled() {
		return storage.ErrStudioMFANotEnrolled
	}
	s.codes[id] = map[string]bool{}
	for _, hash := range hashes {
		s.codes[id][hash] = false
	}
	return nil
}

func (s *fakeMFAStore) StudioRecoveryCodesLeft(_ context.Context, id string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.fail(); err != nil {
		return 0, err
	}
	left := 0
	for _, used := range s.codes[id] {
		if !used {
			left++
		}
	}
	return left, nil
}
