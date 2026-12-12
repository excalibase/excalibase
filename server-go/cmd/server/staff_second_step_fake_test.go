package main

import (
	"context"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// StudioMFA makes the fake platform the staff two-step rule's reader: every account has the second step
// on unless noSecondStep names it.
func (p *fakePlatform) StudioMFA(_ context.Context, userID string) (*domain.StudioMFA, error) {
	if p.noSecondStep[userID] {
		return nil, nil
	}
	enrolled := time.Unix(1_700_000_000, 0)
	return &domain.StudioMFA{UserID: userID, EnrolledAt: &enrolled}, nil
}
