package service

import (
	"context"
	"errors"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/google/uuid"
)

const errLookUpNewestDeploy = "look up the newest deploy: %w"

var resumeRefusals = []error{ErrAppOverPlan, ErrOrgTierUnresolved, ErrAppCapacity, ErrAppNoSandboxNode, k8s.ErrAppNotPaused, k8s.ErrAppNotDeployed}

// diskRefusals leave a resume undone: the app stays as it was, on its old disk.
var diskRefusals = []error{ErrAppDiskUsageAbovePlan, apphost.ErrDiskAbovePlan, ErrOrgTierUnresolved, k8s.ErrAppDiskJob, storagebudget.ErrExceeded}

// ErrAppDeployStarting answers a resume that arrives while a deploy is already bringing the app up: the
// deploy lifts the pause at once, and the app reads as stopped until its rollout finishes.
var ErrAppDeployStarting error = deployStartingError{}

type deployStartingError struct{}

func (deployStartingError) Error() string {
	return "a deploy is already starting this app; wait for it to finish"
}

func (deployStartingError) Unwrap() error { return k8s.ErrAppNotPaused }

// CustomerSentence is what the customer reads of this refusal.
func (e deployStartingError) CustomerSentence() string { return e.Error() }

// refuseResumeDuringDeploy refuses before anything is changed: moving the app to RESUMING would
// supersede the deploy that is running.
func (s *AppDeployService) refuseResumeDuringDeploy(ctx context.Context, namespace string, app *apphost.App) error {
	newest, err := s.deploys.GetLatest(app.ProjectID, app.ID)
	if err != nil {
		return fmt.Errorf(errLookUpNewestDeploy, err)
	}
	if newest == nil || (newest.Status != apphost.DeployStatusPending && newest.Status != apphost.DeployStatusRolling) {
		return nil
	}
	// Any other answer about the workload is left to the steps that follow.
	if _, err := s.runtime.PausedAppReplicas(ctx, namespace, app.ID, app.Name); errors.Is(err, k8s.ErrAppNotPaused) {
		return ErrAppDeployStarting
	}
	return nil
}

// deployToResume is the deploy a resume brings back, unless a deploy is starting the app, and the app under the name its
// copies carry: a rename reaches them only with the next deploy (EXC-1531). Both are read before anything changes: when
// the runtime cannot say what the app runs, the app stays paused and its route untouched.
func (s *AppDeployService) deployToResume(ctx context.Context, namespace string, stored *apphost.App) (*apphost.App, *apphost.Deploy, error) {
	name, err := s.runtime.AppWorkloadName(ctx, namespace, stored.ID, stored.Name)
	if err != nil {
		return nil, nil, fmt.Errorf(wrappedPair, ErrServingUnread, err)
	}
	app := *stored
	app.Name = name
	if err := s.refuseResumeDuringDeploy(ctx, namespace, &app); err != nil {
		return nil, nil, err
	}
	serving, err := s.servingDeploy(ctx, namespace, &app)
	return &app, serving, err
}

func servingID(serving *apphost.Deploy) string {
	if serving == nil {
		return ""
	}
	return serving.ID
}

// resumeSize is what a resume brings back: the paused copies at the plan's size now.
type resumeSize struct {
	tier     domain.TierType
	pod      config.AppTierConfig
	replicas int
}

// admitResume holds a resume to the plan and the room a deploy is held to.
// The pods come back at the organisation's current plan size, so that is the size admitted.
func (s *AppDeployService) admitResume(ctx context.Context, namespace string, app *apphost.App) (resumeSize, error) {
	replicas, err := s.runtime.PausedAppReplicas(ctx, namespace, app.ID, app.Name)
	if err != nil {
		return resumeSize{}, err
	}
	tierType, tier, err := s.appTier(ctx, app, replicas)
	var over *overPlanError
	if errors.As(err, &over) {
		return resumeSize{}, domain.Refuse(ErrAppOverPlan, "the %s plan allows at most %d and the app was paused with %d; scale it down to %d or redeploy it",
			over.tier, over.allowed, replicas, over.allowed)
	}
	if err != nil {
		return resumeSize{}, err
	}
	if err := s.admit(ctx, namespace, &apphost.Deploy{AppID: app.ID}, tier, replicas); err != nil {
		return resumeSize{}, err
	}
	return resumeSize{tier: tierType, pod: tier, replicas: replicas}, nil
}

// notPaused is what a resume answers for an app without a paused copy. When all its deploys failed there is none to bring
// back, and "not paused" would puzzle whoever reads on the page that it is paused.
func (s *AppDeployService) notPaused(app *apphost.App) error {
	newest, newestErr := s.deploys.GetLatest(app.ProjectID, app.ID)
	succeeded, succeededErr := s.deploys.GetLastSucceeded(app.ProjectID, app.ID)
	if newestErr != nil || succeededErr != nil || newest == nil || succeeded != nil {
		return k8s.ErrAppNotPaused
	}
	return fmt.Errorf(wrappedPair, said("no version of this app has started yet, so there is nothing to start again; deploy it first"), k8s.ErrAppNotPaused)
}

// recordResize writes the size down before it is applied, so the history and
// the app record never show less than the cluster may already run.
func (s *AppDeployService) recordResize(app *apphost.App, serving *apphost.Deploy, size resumeSize, actor string) error {
	// The size on record is the newest entry's that succeeded, a resize included; the settings are the serving deploy's.
	sized, err := s.deploys.GetLastSucceeded(app.ProjectID, app.ID)
	if err != nil {
		return fmt.Errorf(historyUnread, err)
	}
	if app.Tier == size.tier && (sized == nil || sized.Config.Tier == size.tier) {
		return nil
	}
	if err := s.deploys.RecordResize(resizeEntry(app, serving, size, actor)); err != nil {
		return fmt.Errorf("record the resize: %w", err)
	}
	return nil
}

func resizeEntry(app *apphost.App, serving *apphost.Deploy, size resumeSize, actor string) *apphost.Deploy {
	base := serving
	if base == nil {
		base = &apphost.Deploy{
			Image:  app.Image,
			Config: apphost.ConfigFromApp(app),
			Spec:   apphost.DeploySpec{Image: app.Image, Env: apphost.EnvSummaries(app.Env), Port: app.Port},
		}
	}
	cfg := base.Config
	cfg.Tier, cfg.Replicas = size.tier, size.replicas
	spec := base.Spec
	spec.Replicas, spec.AppName, spec.Report, spec.EndedBy = size.replicas, app.Name, nil, ""
	spec.Resources = apphost.DeployResources{
		CPURequest: size.pod.CPURequest, CPULimit: size.pod.CPULimit,
		MemoryRequest: size.pod.MemoryRequest, MemoryLimit: size.pod.MemoryLimit,
	}
	now := time.Now().UTC()
	return &apphost.Deploy{
		ID: uuid.NewString(), AppID: app.ID, ProjectID: app.ProjectID,
		Image: base.Image, Spec: spec, Config: cfg,
		Kind: apphost.DeployKindResize, Status: apphost.DeployStatusSucceeded,
		CreatedBy: actor, CreatedAt: now, FinishedAt: &now,
	}
}
