package service

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/freelimits"
	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

// SurgeRecorder keeps the windows the second set of copies of a blue-green switch is billed by (EXC-918).
type SurgeRecorder interface {
	// OpenSurge records a window. The app has one warm set at a time: any window of the app still open ends where this one starts.
	// Recording the same window again changes nothing.
	OpenSurge(ctx context.Context, window apphost.SurgeWindow) error
	// CloseAppSurge ends the app's open window at the time given, or at its own end if that is earlier.
	CloseAppSurge(ctx context.Context, projectID, appID string, at time.Time) error
}

// SetFreeLimits holds every app this service renders to its plan's limits (EXC-899).
func (s *AppDeployService) SetFreeLimits(limits *freelimits.Resolver) { s.limits = limits }

// SetSurgeRecorder makes blue-green switches record their warm copies, while FEATURE_APP_SURGE_BILLING is on.
func (s *AppDeployService) SetSurgeRecorder(recorder SurgeRecorder) { s.surge = recorder }

// surgeOn is whether the warm copies of a switch are recorded to be billed.
func (s *AppDeployService) surgeOn(ctx context.Context) bool {
	return s.surge != nil && features.Enabled(ctx, s.flags, features.AppSurgeBilling)
}

// openSurge records the window of the warm set that stays beside deploy's copies from `from` until `until`: warmID is the
// deploy whose copies those are, so their size is read from its frozen config. A window that cannot be written is
// logged and counted, never fatal: the switch moved traffic, and undoing it would be worse than the unbilled minutes.
func (s *AppDeployService) openSurge(ctx context.Context, deploy *apphost.Deploy, warmID string, from, until time.Time) {
	s.openSurgeAs(ctx, deploy.ID, deploy, warmID, from, until)
}

// openSurgeAs is openSurge with the window recorded under key: a key already recorded, even closed, is not opened again.
func (s *AppDeployService) openSurgeAs(ctx context.Context, key string, deploy *apphost.Deploy, warmID string, from, until time.Time) {
	if !s.surgeOn(ctx) || warmID == "" {
		return
	}
	warm, err := s.deploys.Get(deploy.ProjectID, deploy.AppID, warmID)
	if err != nil || warm == nil {
		log.Printf("deploy %s: its warm copies' size is unknown, so their window is not recorded: %v", deploy.ID, err)
		metrics.CountCreditMeterEvent(metrics.CreditMeterSurgeNotRecorded)
		return
	}
	s.writeSurge(ctx, warm.Config.Tier, warm.Config.Replicas, apphost.SurgeWindow{ProjectID: deploy.ProjectID, AppID: deploy.AppID,
		DeployID: key, From: from.UTC(), Until: until.UTC()})
}

// writeSurge records window for that many copies of the tier.
func (s *AppDeployService) writeSurge(ctx context.Context, tier domain.TierType, copies int, window apphost.SurgeWindow) {
	size, err := planbudget.ReservedCopies(tier, copies)
	if err == nil {
		window.CPUMilli, window.MemoryBytes = size.CPUMilli, size.MemoryBytes
		err = s.surge.OpenSurge(ctx, window)
	}
	if err != nil {
		log.Printf("deploy %s: record the window of its extra copies: %v", window.DeployID, err)
		metrics.CountCreditMeterEvent(metrics.CreditMeterSurgeNotRecorded)
	}
}

// billCanary bills the copies the canary runs beside the serving ones, from now until `until`, in place of what was
// billed for it before. The window has a key of its own: the deploy's is the warm set's after a promote. The caller
// holds the app's lease.
func (s *AppDeployService) billCanary(ctx context.Context, deploy *apphost.Deploy, copies int, until time.Time) {
	if !s.surgeOn(ctx) {
		return
	}
	now := time.Now().UTC()
	if !until.After(now) {
		s.closeSurge(ctx, deploy.ProjectID, deploy.AppID)
		return
	}
	s.writeSurge(ctx, deploy.Config.Tier, copies, apphost.SurgeWindow{ProjectID: deploy.ProjectID, AppID: deploy.AppID,
		DeployID: fmt.Sprintf("%s/canary/%d", deploy.ID, now.UnixNano()), From: now, Until: until.UTC()})
}

// closeSurge ends the app's warm window now: its warm copies were overwritten by the next deploy, or stopped with the app.
func (s *AppDeployService) closeSurge(ctx context.Context, projectID, appID string) {
	if !s.surgeOn(ctx) {
		return
	}
	if err := s.surge.CloseAppSurge(ctx, projectID, appID, time.Now().UTC()); err != nil {
		log.Printf("app %s: end the window of its warm copies: %v", appID, err)
		metrics.CountCreditMeterEvent(metrics.CreditMeterSurgeNotRecorded)
	}
}
