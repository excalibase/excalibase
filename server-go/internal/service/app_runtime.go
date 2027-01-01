package service

import (
	"context"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// AppRuntime is what the app services ask of whatever runs apps (EXC-575):
// the Kubernetes client, or a single Docker or Podman host. "namespace" is the
// project's scope there, inst.Namespace; both take the same rendered workload.
type AppRuntime interface {
	ApplyAppWorkload(ctx context.Context, namespace string, workload *k8s.AppWorkload) error
	WaitForAppRollout(ctx context.Context, namespace, name, deployID string, timeout time.Duration) error
	AppAvailableReplicas(ctx context.Context, namespace, name string) (int32, error)
	// AppReadyReplicas counts the copies traffic can reach now, without the settling time AppAvailableReplicas waits out.
	AppReadyReplicas(ctx context.Context, namespace, name string) (int32, error)
	// PrepareAppSwitch gets the new image onto the node an app with a disk serves from, before its old copy stops (EXC-917).
	PrepareAppSwitch(ctx context.Context, namespace, name string, workload *k8s.AppWorkload, timeout time.Duration) error
	// RunPreDeploy runs the deploy's pre-deploy command in a one-off container of the new image, to its end or to timeout (EXC-907).
	RunPreDeploy(ctx context.Context, namespace string, workload *k8s.AppWorkload, timeout time.Duration) (k8s.PreDeployResult, error)
	// DeployLogTail is the end of the log of the copies a deploy started.
	DeployLogTail(ctx context.Context, namespace, appID, name, deployID string, lines int) (string, error)
	// RollBackAppWorkload discards a deploy that did not become healthy and makes restore, the previous
	// deploy, run again, returning once it is ready; a nil restore only discards the failed copies.
	RollBackAppWorkload(ctx context.Context, namespace, failedDeployID string, restore *k8s.AppWorkload) error
	PauseAppWorkload(ctx context.Context, namespace, appID string) error
	ResumeAppWorkload(ctx context.Context, namespace, appID, appName string, tier domain.TierType, timeout time.Duration) error
	PausedAppReplicas(ctx context.Context, namespace, appID, appName string) (int, error)
	AppWorkloadName(ctx context.Context, namespace, appID, appName string) (string, error)
	// PausedAppImages are the images a resume would run, read from the paused workload itself.
	PausedAppImages(ctx context.Context, namespace, appID, appName string) ([]string, error)
	WaitForAppPodsGone(ctx context.Context, namespace, appID string, timeout time.Duration) error
	DeleteAppWorkload(ctx context.Context, namespace, appID string, timeout time.Duration) error
	PruneAppWorkload(ctx context.Context, namespace, appID, keepName string, timeout time.Duration) error
	// WithdrawPreviewDatabase takes the project's database from a running preview now, not at its next deploy (EXC-660).
	WithdrawPreviewDatabase(ctx context.Context, namespace, appID, appName string) error
	WithdrawProjectWorkloads(ctx context.Context, namespace string, opts k8s.WithdrawOptions) error
	RestartFunctionRuntime(ctx context.Context, namespace string) error
	RestoreAppRoute(ctx context.Context, namespace string, app *apphost.App, opts k8s.AppRouteOptions) error

	CreateAppDisk(ctx context.Context, namespace string, app *apphost.App, storageClass string, opts k8s.DiskJobOptions) error
	GrowAppDisk(ctx context.Context, namespace, appID string, generation int, size string) error
	AppDiskUsage(ctx context.Context, namespace, appID string, disk apphost.AppDisk, opts k8s.DiskJobOptions) (k8s.AppDiskUsage, error)
	CopyAppDisk(ctx context.Context, namespace string, app *apphost.App, to apphost.AppDisk, storageClass string, opts k8s.DiskJobOptions) error
	DeleteOtherAppDisks(ctx context.Context, namespace, appID string, keep int, timeout time.Duration) error
	RepointAppDisk(ctx context.Context, namespace, appID, claim string) error

	AppLogs(ctx context.Context, namespace, appID string, opts k8s.AppLogOptions) (k8s.AppLogPage, error)
	DeleteRegistryPullSecrets(ctx context.Context, namespace, registry string) error
	RefreshRegistryPullSecrets(ctx context.Context, namespace, projectID string, auth k8s.RegistryAuth) ([]string, error)

	SyncAppDomains(ctx context.Context, namespace string, app *apphost.App, hosts []string, opts k8s.AppDomainOptions) error
	AppDomainCertificate(ctx context.Context, namespace, appName, host string) (k8s.CertificateState, error)
	RetryCertificateRequest(ctx context.Context, namespace, name, uid string) error
	AppHostCertificate(ctx context.Context, namespace, appName string) (k8s.CertificateState, error)
	AttachIssuedAppHostCertificates(ctx context.Context) error

	SetAppPrivateNetwork(ctx context.Context, namespace string, open bool) error
	AppPrivateNetworkOpen(ctx context.Context, namespace string) (bool, error)
	EnsureNamespaceQuota(ctx context.Context, namespace string, quota k8s.NamespaceQuota) error

	GetClusterCapacity(ctx context.Context) (k8s.ClusterCapacity, error)
	LiveAppPods(ctx context.Context, namespace, appID string) (k8s.AppPods, error)
	AppRestarts(ctx context.Context, namespace, appID string) (k8s.AppRestarts, error)
	RuntimeClassPlacement(ctx context.Context, name string) (k8s.RuntimePlacement, error)
	// AppliedLimits are the plan limits the app runs under now; false when there is nothing live to read.
	AppliedLimits(ctx context.Context, namespace string, app *apphost.App) (config.PlanLimits, bool, error)
	// ApplyAppLimits brings a running app to limits in place, with no deploy: on Kubernetes the route, the
	// Service and the pod template's cap (which rolls the pods; it waits for them), on a single host the
	// route record and the containers' qdisc.
	ApplyAppLimits(ctx context.Context, namespace string, app *apphost.App, limits config.PlanLimits, route k8s.AppRouteOptions) error
	// LiveAppDeploy is the id of the deploy whose workload the app runs now; "" when none is recorded, which
	// is an app made before deploys were recorded on its workload.
	LiveAppDeploy(ctx context.Context, namespace string, app *apphost.App) (string, error)
}
