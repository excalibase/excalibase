package service

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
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
	if !s.surgeOn(ctx) || warmID == "" {
		return
	}
	warm, err := s.deploys.Get(deploy.ProjectID, deploy.AppID, warmID)
	if err != nil || warm == nil {
		log.Printf("deploy %s: its warm copies' size is unknown, so their window is not recorded: %v", deploy.ID, err)
		metrics.CountCreditMeterEvent(metrics.CreditMeterSurgeNotRecorded)
		return
	}
	size, err := planbudget.ReservedCopies(warm.Config.Tier, warm.Config.Replicas)
	if err != nil {
		log.Printf("deploy %s: the size of its warm copies cannot be read, so their window is not recorded: %v", deploy.ID, err)
		metrics.CountCreditMeterEvent(metrics.CreditMeterSurgeNotRecorded)
		return
	}
	window := apphost.SurgeWindow{ProjectID: deploy.ProjectID, AppID: deploy.AppID, DeployID: deploy.ID,
		From: from.UTC(), Until: until.UTC(), CPUMilli: size.CPUMilli, MemoryBytes: size.MemoryBytes}
	if err := s.surge.OpenSurge(ctx, window); err != nil {
		log.Printf("deploy %s: record the window of its warm copies: %v", deploy.ID, err)
		metrics.CountCreditMeterEvent(metrics.CreditMeterSurgeNotRecorded)
	}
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
