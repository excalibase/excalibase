package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
)

// SetDomainSync wires what puts an app's custom domains back on its route.
func (s *AppDeployService) SetDomainSync(sync func(ctx context.Context, namespace string, app *apphost.App) error) {
	s.domainSync = sync
}

// secondLook is how long a release's later start of a FAILED app holds the app: its copies were started by the first
// and had minutes to come up. It is shorter than a deploy waits for its turn, so the owner's cure always gets in.
const secondLook = defaultDeployLeaseWait - 10*time.Second

// startFailed are the answers of a start that was made and came to nothing: the app's fault or ours, the answer does
// not say. startRefused are those that last until the customer changes the plan or the disk. A full cluster is neither.
var (
	startFailed  = []error{k8s.ErrAppRollout, k8s.ErrAppNotPaused, k8s.ErrAppDiskJob}
	startRefused = []error{ErrAppOverPlan, ErrAppDiskUsageAbovePlan, apphost.ErrDiskAbovePlan, storagebudget.ErrExceeded}
)

// markFailedStart tells a release that its start was a try, and not "later".
func markFailedStart(ctx context.Context, err error) error {
	if !apphost.IsForRelease(ctx) || errors.Is(err, ErrAppDeployStarting) {
		return err
	}
	is := func(target error) bool { return errors.Is(err, target) }
	switch {
	case is(k8s.ErrAppNotDeployed):
		return fmt.Errorf(wrappedPair, apphost.ErrNothingToStart, err)
	case slices.ContainsFunc(startRefused, is):
		return fmt.Errorf(wrappedPair, apphost.ErrStartRefused, err)
	case slices.ContainsFunc(startFailed, is):
		return fmt.Errorf(wrappedPair, apphost.ErrStartFailed, err)
	}
	return err
}

// rolloutWait is how long a start waits for the app under its lease.
func (s *AppDeployService) rolloutWait(ctx context.Context, was string) time.Duration {
	if apphost.IsForRelease(ctx) && was == apphost.StatusFailed {
		return min(secondLook, s.timeout)
	}
	return s.timeout
}

const theProjectUnread = "read the project: %w"

// refuseReleaseStart keeps a release from starting an app in a project that is not servable.
func (s *AppDeployService) refuseReleaseStart(ctx context.Context, projectID string) error {
	if !apphost.IsForRelease(ctx) {
		return nil
	}
	inst, err := s.instances.FindByProjectID(projectID)
	if err != nil {
		return fmt.Errorf(theProjectUnread, err)
	}
	if inst != nil && inst.Status == string(domain.StatusRestoring) {
		return apphost.ErrProjectNotYet
	}
	if inst != nil && domain.IsNotServable(inst.Status) {
		return apphost.ErrProjectNotServable
	}
	return nil
}
