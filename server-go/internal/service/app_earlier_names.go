package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// releaseDiskFromEarlierNames stops what a renamed app still runs under an
// earlier name before the new workload is applied: that pod holds the disk,
// and the new one could never mount it while it runs.
func (s *AppDeployService) releaseDiskFromEarlierNames(ctx context.Context, namespace string, app *apphost.App) error {
	if app.Disk == nil {
		return nil
	}
	if err := s.runtime.PruneAppWorkload(ctx, namespace, app.ID, app.Name, s.stopTimeout); err != nil {
		return fmt.Errorf("stop what the app ran under an earlier name, which holds its disk: %w", earlierNameStop(err))
	}
	return nil
}

// earlierNameStop words copies under an app's earlier name that would not stop, without naming them.
func earlierNameStop(err error) error {
	if !errors.Is(err, k8s.ErrAppPodsRemain) {
		return err
	}
	return fmt.Errorf(wrappedPair, domain.Refuse(k8s.ErrAppPodsRemain,
		"the copies under the app's earlier name did not stop. Try the deploy again"), err)
}
