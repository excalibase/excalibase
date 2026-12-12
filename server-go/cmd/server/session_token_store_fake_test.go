package main

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func (s *policyTokenStore) CreateSessionToken(_ context.Context, t *domain.AccessToken, _ domain.StudioSessionOrigin) error {
	s.ByHash[t.TokenHash] = t
	return nil
}
