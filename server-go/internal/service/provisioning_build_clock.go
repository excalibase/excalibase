package service

import (
	"context"
	"time"
)

func (s *ProvisioningService) buildLimit() time.Duration {
	if s.buildTimeout > 0 {
		return s.buildTimeout
	}
	return defaultBuildTimeout
}

func (s *ProvisioningService) startBuildClock(ctx context.Context, limit time.Duration, passed error) (context.Context, context.CancelFunc) {
	if s.buildClock != nil {
		return s.buildClock(ctx, limit, passed)
	}
	return context.WithTimeoutCause(ctx, limit, passed)
}
