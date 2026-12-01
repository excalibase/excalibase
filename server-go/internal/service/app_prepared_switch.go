package service

import (
	"context"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// preparePullTimeout bounds the wait for the new image to be on the node; past it the switch goes on without the saving.
const preparePullTimeout = 2 * time.Minute

// prepareSwitch gets an app with a disk ready for its switch while the old copy still serves (EXC-917):
// the runtime pulls the new image onto the node, or makes the new containers first. An image that cannot be
// pulled fails the deploy here, before the old copy is stopped.
func (s *AppDeployService) prepareSwitch(ctx context.Context, target *apphost.App, workload *k8s.AppWorkload, namespace string) error {
	if target.Disk == nil || target.Replicas == 0 || !features.Enabled(ctx, s.flags, features.AppDiskPreparedSwitch) {
		return nil
	}
	workload.PreparedSwitch = true
	if err := s.runtime.PrepareAppSwitch(ctx, namespace, k8s.AppObjectName(target.Name), workload, min(s.timeout, preparePullTimeout)); err != nil {
		return fmt.Errorf("get the new version ready before the switch: %w", err)
	}
	return nil
}
