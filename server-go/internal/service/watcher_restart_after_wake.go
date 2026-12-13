package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// WatcherRestartAfterWake restarts a project's CDC watchers once the serverless
// pool woke its database (EXC-995). It takes the project's lease for a watcher
// restart, which admits only an ACTIVE project, so a pause cannot find a watcher
// put back. Another operation holding the project is waited out for up to wait,
// asking again every poll; any other refusal is returned at once.
func WatcherRestartAfterWake(
	hold func(ctx context.Context, projectID string) (*domain.DatabaseInstance, func(), error),
	restart func(ctx context.Context, inst *domain.DatabaseInstance) error,
	wait, poll time.Duration,
) func(ctx context.Context, projectID string) error {
	return func(ctx context.Context, projectID string) error {
		deadline := time.Now().Add(wait)
		for {
			inst, release, err := hold(ctx, projectID)
			if err == nil {
				defer release()
				return restart(ctx, inst)
			}
			if !errors.Is(err, storage.ErrProjectBusy) || !time.Now().Before(deadline) {
				return fmt.Errorf("restart the watchers of %s: %w", projectID, err)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(poll):
			}
		}
	}
}
