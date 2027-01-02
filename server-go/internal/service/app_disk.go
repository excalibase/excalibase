package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const (
	// OperationAppDiskResize holds an app's lease while its disk grows.
	OperationAppDiskResize ProjectOperation = "app disk resize"
	// OperationAppDiskUsage holds it while the disk's usage is read.
	OperationAppDiskUsage ProjectOperation = "app disk usage"
	// recentDeploysScanned bounds the search for the deploy an app runs.
	recentDeploysScanned = 50
)

var (
	// ErrAppDiskDeleteUnconfirmed refuses to erase an app's disk without the caller saying so.
	ErrAppDiskDeleteUnconfirmed = errors.New("the app has a disk; deleting the app erases the disk and everything on it, so confirm it with confirmDeleteDisk")
	// ErrAppDiskSameSize refuses a resize to the size the disk already has.
	ErrAppDiskSameSize = errors.New("the disk is already that size")
	// ErrAppHasNoDisk refuses to resize a disk the app does not have.
	ErrAppHasNoDisk = errors.New("the app has no disk")
	// ErrAppDiskOnlyGrows refuses a smaller disk.
	ErrAppDiskOnlyGrows = errors.New("an app's disk can only grow; choose a larger size")
	errNoDiskLimits     = detailed(ErrOrgTierUnresolved, "no source for the plan's app disk cap")
)

// TierConfigSource reads a plan's current limits, admin edits included.
type TierConfigSource interface {
	TierConfig(ctx context.Context, tier domain.TierType) (config.TierConfig, error)
}

type appDiskLimits struct {
	plans PlanTiers
	tiers TierConfigSource
}

// NewAppDiskLimits caps an app's disk by its organisation's current plan.
func NewAppDiskLimits(plans PlanTiers, tiers TierConfigSource) apphost.DiskLimits {
	return appDiskLimits{plans: plans, tiers: tiers}
}

func (l appDiskLimits) MaxDiskBytes(ctx context.Context, projectID string) (int64, error) {
	if l.plans == nil || l.tiers == nil {
		return 0, errNoDiskLimits
	}
	tier, err := l.plans.ProjectPlanTier(ctx, projectID)
	if err != nil {
		return 0, withDetail(ErrOrgTierUnresolved, "%v", err)
	}
	tc, err := l.tiers.TierConfig(ctx, tier)
	if err != nil {
		return 0, withDetail(ErrOrgTierUnresolved, "%v", err)
	}
	limit, err := apphost.PlanDiskBytes(tc.MaxAppDiskSize)
	if err != nil {
		return 0, withDetail(ErrOrgTierUnresolved, "%v", err)
	}
	return limit, nil
}

func (s *AppDeployService) SetDiskLimits(limits apphost.DiskLimits) { s.diskLimits = limits }

// SetDiskJobs sets how the usage probe runs and a new disk is opened.
func (s *AppDeployService) SetDiskJobs(opts k8s.DiskJobOptions) { s.diskJobs = opts }

// diskJobsFor are the disk job options with the claim mode the flag asks for.
func (s *AppDeployService) diskJobsFor(ctx context.Context) k8s.DiskJobOptions {
	jobs := s.diskJobs
	jobs.ReadWriteOncePod = true
	return jobs
}

func (s *AppDeployService) planDiskBytes(ctx context.Context, projectID string) (int64, error) {
	if s.diskLimits == nil {
		return 0, errNoDiskLimits
	}
	return s.diskLimits.MaxDiskBytes(ctx, projectID)
}

// checkDiskFitsPlan refuses to start or deploy an app whose disk is above the plan the organisation is on now. It asks
// and changes nothing in the cluster: the disk and a version that runs stay as they are.
func (s *AppDeployService) checkDiskFitsPlan(ctx context.Context, app *apphost.App) error {
	if app.Disk == nil {
		return nil
	}
	limit, err := s.planDiskBytes(ctx, app.ProjectID)
	if err != nil {
		return err
	}
	size, err := app.Disk.Bytes()
	if err != nil || size <= limit {
		return err
	}
	allowed := "allows " + apphost.FormatDiskSize(limit)
	if limit < apphost.MinDiskBytes {
		allowed = "offers no app disks"
	}
	return domain.Refuse(apphost.ErrDiskAbovePlan, "it is %s and the plan %s. What is on the disk is kept. Write to support", app.Disk.Size, allowed)
}

// refuseStart leaves a stopped app as it is. One whose earlier start was cut off reads "resuming" and may have copies:
// it is stopped, so its owner sees a paused app and not one that starts for ever.
func (s *AppDeployService) refuseStart(ctx context.Context, namespace string, app *apphost.App, cause error) error {
	if app.Status != apphost.StatusResuming || !errors.Is(cause, apphost.ErrDiskAbovePlan) {
		return cause
	}
	if err := s.stopForDisk(ctx, namespace, app.ID); err != nil {
		return errors.Join(cause, err)
	}
	_, err := s.apps.Transition(app.ProjectID, app.ID, []string{apphost.StatusResuming}, apphost.StatusStopped)
	return errors.Join(cause, err)
}

// stopForDisk scales the app to zero and waits until no pod holds its disk.
func (s *AppDeployService) stopForDisk(ctx context.Context, namespace, appID string) error {
	if err := s.runtime.PauseAppWorkload(ctx, namespace, appID); err != nil && !errors.Is(err, k8s.ErrAppNotDeployed) {
		return fmt.Errorf("stop the app: %w", err)
	}
	if err := s.runtime.WaitForAppPodsGone(ctx, namespace, appID, s.stopTimeout); err != nil {
		return fmt.Errorf("stop the app: %w", err)
	}
	return nil
}

func (s *AppDeployService) recordDisk(app *apphost.App, disk apphost.AppDisk) (*apphost.App, error) {
	updated := *app
	updated.Disk = &disk
	if err := s.apps.Update(&updated, app.Version); err != nil {
		return nil, fmt.Errorf("record the app's disk: %w", err)
	}
	updated.Version = app.Version + 1
	return &updated, nil
}

// failOverPlan ends a deploy the plan's disk cap refuses. The version that runs keeps running, and an app that does not
// run keeps its status.
func (s *AppDeployService) failOverPlan(ctx context.Context, deploy *apphost.Deploy, app *apphost.App, namespace, name string, cause error) {
	if app.Status == apphost.StatusRunning {
		s.fail(ctx, deploy, cause, namespace, name)
		return
	}
	s.dropGapMeter(deploy.ID)
	s.finish(deploy, apphost.DeployStatusFailed, s.failureReason(deploy, cause, namespace), "")
}

// ResizeAppDisk grows the app's disk up to its plan's cap. Growing asks the claim
// first: a record behind a grown claim is harmless, one ahead of it would show
// a size nobody has.
func (s *AppDeployService) ResizeAppDisk(ctx context.Context, projectID, appID, size string) (*apphost.App, error) {
	ctx = context.WithoutCancel(ctx)
	release, err := s.holdApp(ctx, projectID, appID, OperationAppDiskResize)
	if err != nil {
		return nil, err
	}
	defer release()
	app, err := s.lookupApp(projectID, appID)
	if err != nil {
		return nil, err
	}
	if app.Disk == nil {
		return nil, ErrAppHasNoDisk
	}
	target := apphost.AppDisk{MountPath: app.Disk.MountPath, Size: size, Generation: app.Disk.Generation}
	want, err := target.Bytes()
	if err != nil {
		return nil, err
	}
	have, err := app.Disk.Bytes()
	if err != nil {
		return nil, err
	}
	if want == have {
		return nil, fmt.Errorf("%w: %s", ErrAppDiskSameSize, app.Disk.Size)
	}
	if want < have {
		return nil, ErrAppDiskOnlyGrows
	}
	limit, err := s.planDiskBytes(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if err := apphost.CheckDiskWithinPlan(&target, limit); err != nil {
		return nil, err
	}
	return s.growDisk(ctx, app, target)
}

func (s *AppDeployService) growDisk(ctx context.Context, app *apphost.App, target apphost.AppDisk) (*apphost.App, error) {
	if err := s.growClaim(ctx, app, target.Size); err != nil {
		return nil, err
	}
	return s.recordDisk(app, target)
}

// growClaim treats a disk no deploy has created as grown: the first deploy
// creates it at the recorded size.
func (s *AppDeployService) growClaim(ctx context.Context, app *apphost.App, size string) error {
	namespace, err := s.namespaceFor(app.ProjectID)
	if errors.Is(err, errNoAppNamespace) {
		return nil
	}
	if err != nil {
		return err
	}
	err = s.runtime.GrowAppDisk(ctx, namespace, app.ID, app.Disk.Generation, size)
	if errors.Is(err, k8s.ErrAppDiskNotCreated) {
		return nil
	}
	return err
}

// AppDiskReport is an app's disk against its plan. UsedBytes and
// FilesystemBytes are what the volume's filesystem reports, absent until a
// deploy has created the disk.
type AppDiskReport struct {
	MountPath       string     `json:"mountPath"`
	Size            string     `json:"size"`
	SizeBytes       int64      `json:"sizeBytes"`
	UsedBytes       *int64     `json:"usedBytes,omitempty"`
	FilesystemBytes *int64     `json:"filesystemBytes,omitempty"`
	PlanMax         string     `json:"planMax"`
	PlanMaxBytes    int64      `json:"planMaxBytes"`
	OverPlan        bool       `json:"overPlan"`
	MeasuredAt      *time.Time `json:"measuredAt,omitempty"`
}

// AppDiskStatus measures the app's disk. It takes the app's lease, so a
// measurement never races a resize.
func (s *AppDeployService) AppDiskStatus(ctx context.Context, projectID, appID string) (*AppDiskReport, error) {
	release, err := s.holdApp(ctx, projectID, appID, OperationAppDiskUsage)
	if err != nil {
		return nil, err
	}
	defer release()
	app, err := s.lookupApp(projectID, appID)
	if err != nil {
		return nil, err
	}
	if app.Disk == nil {
		return nil, ErrAppHasNoDisk
	}
	size, err := app.Disk.Bytes()
	if err != nil {
		return nil, err
	}
	limit, err := s.planDiskBytes(ctx, projectID)
	if err != nil {
		return nil, err
	}
	report := &AppDiskReport{
		MountPath: app.Disk.MountPath, Size: app.Disk.Size, SizeBytes: size,
		PlanMax: apphost.FormatDiskSize(limit), PlanMaxBytes: limit, OverPlan: size > limit,
	}
	namespace, err := s.namespaceFor(projectID)
	if errors.Is(err, errNoAppNamespace) {
		return report, nil
	}
	if err != nil {
		return nil, err
	}
	usage, err := s.runtime.AppDiskUsage(ctx, namespace, app.ID, *app.Disk, s.diskJobs)
	if errors.Is(err, k8s.ErrAppDiskNotCreated) {
		return report, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read how much of the app's disk is used: %w", err)
	}
	now := time.Now().UTC()
	report.UsedBytes, report.FilesystemBytes, report.MeasuredAt = &usage.UsedBytes, &usage.SizeBytes, &now
	return report, nil
}

func (s *AppDeployService) lastSucceededDeploy(app *apphost.App) (*apphost.Deploy, error) {
	deploys, err := s.deploys.ListByApp(app.ProjectID, app.ID, recentDeploysScanned)
	if err != nil {
		return nil, err
	}
	for _, deploy := range deploys {
		if deploy.Status == apphost.DeployStatusSucceeded && deploy.Kind == apphost.DeployKindDeploy {
			return deploy, nil
		}
	}
	return nil, nil
}
