package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// restartingDatabase are the words of a database that is going down or coming up (or whose container is being replaced): a statement that meets one is
// asked again, one that meets anything else is not.
var restartingDatabase = []string{"the database system is", ".s.PGSQL.5432: No such file or directory", "container not found"}

func isRestarting(err error) bool {
	if err == nil {
		return false
	}
	for _, words := range restartingDatabase {
		if strings.Contains(err.Error(), words) {
			return true
		}
	}
	return false
}

// afterRestart runs a step of the promotion on the promoted database, and runs it again while the database is
// restarting. CloudNativePG restarts the instance once more after the cluster is switched off replica mode, and it
// can do so just after the database first reports it left recovery. Every step may run again, so a retry is safe.
func (s *ProvisioningService) afterRestart(ctx context.Context, what string, step func() error) error {
	ctx, cancel := context.WithTimeout(ctx, replicaPromoteWait)
	defer cancel()
	for {
		err := step()
		if !isRestarting(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: the database kept restarting until the wait ended: %w", what, errors.Join(ctx.Err(), err))
		case <-time.After(replicaPromotePoll):
		}
	}
}
