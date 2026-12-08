package service

import (
	"context"
	"errors"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/abuse"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/appregistry"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/freelimits"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/trust"
	"github.com/google/uuid"
)

// Large images need time to pull.
const defaultAppRolloutTimeout = 10 * time.Minute

var errNoAppNamespace = errors.New("the project has no namespace to deploy into")

// errRouteDomains wraps a failure to route the app's custom domains under the name it now runs as.
const errRouteDomains = "route the app's custom domains: %w"

// activeRollout lets a newer deploy cancel an earlier one's rollout wait.
type activeRollout struct {
	deployID string
	revision int
	cancel   context.CancelFunc
	// done closes once the watch has wound down and given its claim up.
	done chan struct{}
}

// errClaimLost is why a watch was cancelled when its claim could not be kept: whatever the
// watch still holds in hand it must not write, since another replica may now own the deploy.
var errClaimLost = errors.New("the deploy watch claim was lost")

// fencedOut reports that the watch holding this copy of the deploy lost its claim, and so
// writes nothing: the replica that took the deploy over owns its status and its report.
func (s *AppDeployService) fencedOut(deploy *apphost.Deploy) bool {
	if deploy.Fenced == nil || !deploy.Fenced() {
		return false
	}
	log.Printf("deploy %s: not written, this replica no longer owns it", deploy.ID)
	return true
}

// fenced reports a watch cancelled because its claim was lost.
func fenced(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), errClaimLost)
}

type AppDeployService struct {
	apps      apphost.Store
	deploys   apphost.DeployStore
	runtime   AppRuntime
	instances storage.InstanceStore
	resolver  k8s.Resolver
	// render carries the sandbox runtime class and extra egress deny ranges.
	render  k8s.AppRenderOptions
	timeout time.Duration
	// stopTimeout bounds a pause's and a deletion's wait for the pods to be gone.
	stopTimeout time.Duration
	// deployLeaseWait is how long a deploy queues behind another operation on the app.
	deployLeaseWait time.Duration
	// lifecycleLeaseWait is how long a pause, resume or deletion queues behind
	// another operation, such as the disk measurement Studio runs after each one.
	lifecycleLeaseWait time.Duration
	claimer            ProjectOperationClaimer
	secrets            AppSecretPurger
	// registries reads the pull credential for the image's registry; nil when no vault is configured.
	registries RegistryCredentialFinder
	// corsOrigins releases the allowlist origin an app added; nil leaves it.
	corsOrigins CorsOriginReleaser
	// previews removes an app's pull request previews before the app goes; nil where there are none (EXC-660).
	previews PreviewRemover
	// images resolves a named image to the digest a deploy pins.
	images ImageResolver
	// volumes reads an image's declared VOLUMEs at deploy; nil in tests that do not need them.
	volumes ImageVolumeReader
	// localRegistries are operator registries never dialled (self-host only).
	localRegistries []string
	// internal is the platform's own registry for git builds (EXC-540); nil without one.
	internal        *appregistry.Internal
	plans           PlanTiers
	headroomPercent int
	// quotaTiers sizes the namespace quota from the plan (EXC-524).
	quotaTiers TierConfigSource
	// diskLimits caps an app's disk by its organisation's plan.
	diskLimits apphost.DiskLimits
	// diskJobs runs the disk usage probe and the copy that lowers a disk.
	diskJobs k8s.DiskJobOptions
	// appRoutes is set when app hosting is on and the platform routes apps.
	appRoutes bool
	// domainSync routes the app's custom domains under the name it is deployed as.
	domainSync func(ctx context.Context, namespace string, app *apphost.App) error
	// async lets tests run the rollout wait inline instead of in a goroutine.
	async func(func())
	// proxyGuard refuses proxy and VPN nodes (EXC-755); nil allows every app.
	proxyGuard *abuse.AppGuard
	// flags decides the dark features this service reads; nil is everything off.
	flags features.Flags
	// orgGuard refuses an organisation whose owner is abuse-suspended (EXC-843); nil allows all.
	orgGuard *orgguard.Guard
	// containerGate refuses to start a container for a limited owner (EXC-899); nil allows all.
	containerGate *trust.Gate
	// limits holds an app to its plan's egress cap and WebSocket rule (EXC-899); nil limits nothing.
	limits *freelimits.Resolver
	// limitSweep is held while EnforceFreeLimits runs; a request made meanwhile makes it run again.
	limitSweep  sync.Mutex
	limitsDirty atomic.Bool
	// limitHook runs on every tick of the leading replica's limit sweeper (EXC-844).
	limitHook func(ctx context.Context)
	// runtimeLimiter holds function runtimes to their plan's limits on each limits pass (EXC-899); nil does nothing.
	runtimeLimiter RuntimeLimiter
	// rolloutsResumed: the rollout sweeper has looked at the deploys left unfinished once.
	rolloutsResumed atomic.Bool
	// appHostingOff: limits passes leave apps alone; only function runtimes are held to their plan.
	appHostingOff  atomic.Bool
	lastLimitSweep time.Time
	limitPause     time.Duration

	// owner names this replica in the claims it holds on the deploys it watches; claimLease is
	// how long a claim lives unrenewed, claimRenew how often a watch renews it.
	owner                  string
	claimLease, claimRenew time.Duration
	// claimHolder is which of this replica's watches (by number) holds each deploy's claim; claimMu
	// keeps a claim being taken and a stale release from interleaving.
	claimMu     sync.Mutex
	claimSeq    uint64
	claimHolder map[string]uint64
	releasing   atomic.Bool   // set once this replica is stopping: no renewal may take a claim back
	releaseWait time.Duration // how long ReleaseClaims waits for watches to wind down

	mu     sync.Mutex
	active map[string]*activeRollout // keyed by app id
	// gapMeters measure the switch of disk apps' deploys, keyed by deploy id; gapPoll is the sampling interval.
	gapMu       sync.Mutex
	gapMeters   map[string]*gapMeter
	gapPoll     time.Duration
	gapLifetime time.Duration
	// enforcing lets one plan-change sweep run at a time.
	enforcing sync.Mutex
	// standbyDefault and standbyMax are minutes: how long a blue-green switch keeps the old copies warm
	// when the app asks for none, and the most it may ask for; zero is the built-in value (EXC-918).
	standbyDefault, standbyMax int
	// sweepTicks counts the rollout sweeper's passes, to thin the standby sweep while the flag is off.
	sweepTicks atomic.Uint64
}

func NewAppDeployService(
	apps apphost.Store,
	deploys apphost.DeployStore,
	runtime AppRuntime,
	instances storage.InstanceStore,
	resolver k8s.Resolver,
	render k8s.AppRenderOptions,
) *AppDeployService {
	return &AppDeployService{
		apps: apps, deploys: deploys, runtime: runtime, instances: instances, resolver: resolver,
		render:             render,
		timeout:            defaultAppRolloutTimeout,
		stopTimeout:        defaultAppStopTimeout,
		deployLeaseWait:    defaultDeployLeaseWait,
		lifecycleLeaseWait: defaultLifecycleLeaseWait,
		claimer:            newInProcessOperationClaimer(),
		async:              func(f func()) { go f() },
		active:             make(map[string]*activeRollout),
		claimHolder:        make(map[string]uint64),
		owner:              defaultReplicaID(),
		claimLease:         defaultDeployClaimLease,
		claimRenew:         defaultDeployClaimLease / 3,
		releaseWait:        defaultReleaseWait,
		limitPause:         limitPause,
	}
}

// RegistryCredentialFinder answers which credential, if any, pulls from a registry.
type RegistryCredentialFinder interface {
	Lookup(projectID, registry string) (*apphost.RegistryCredential, error)
}

func (s *AppDeployService) SetRegistryCredentials(registries RegistryCredentialFinder) {
	s.registries = registries
}

// CorsOriginReleaser removes the CORS origin an app added (EXC-544).
type CorsOriginReleaser interface {
	ReleaseAppCorsOrigins(ctx context.Context, projectID, appID string) ([]string, error)
}

// SetCorsOriginReleaser makes deleting an app remove the origin it added.
func (s *AppDeployService) SetCorsOriginReleaser(origins CorsOriginReleaser) {
	s.corsOrigins = origins
}

// PreviewRemover removes every pull request preview of an app: their hidden apps refer to it, so they go first.
type PreviewRemover interface {
	RemoveAllOf(ctx context.Context, projectID, appID string) error
	// RemoveAllInProject removes the previews of every app of the project, for its deletion or suspension.
	RemoveAllInProject(ctx context.Context, projectID string) error
}

// SetPreviewRemover makes deleting an app remove its previews first.
func (s *AppDeployService) SetPreviewRemover(previews PreviewRemover) { s.previews = previews }

// PreviewRemoverWired says whether deleting an app removes its previews first.
func (s *AppDeployService) PreviewRemoverWired() bool { return s.previews != nil }

// pullAuth fails rather than pull anonymously when the credential cannot be
// read. Every rollout passes here, so it is also where an image on the
// platform's registry is held to the app's own repository, by digest.
func (s *AppDeployService) pullAuth(app *apphost.App, image string) (*k8s.RegistryAuth, error) {
	projectID := app.ProjectID
	if s.internal.Names(image) {
		if err := s.ownInternalImage(app, image); err != nil {
			return nil, err
		}
	}
	cred, err := s.registryCredential(projectID, image)
	if err != nil || cred == nil {
		return nil, err
	}
	return &k8s.RegistryAuth{Registry: apphost.ImageRegistry(image), Username: cred.Username, Password: cred.Password}, nil
}

// registryCredential is the project's saved credential for the image's
// registry, or nil when it has none.
func (s *AppDeployService) registryCredential(projectID, image string) (*apphost.RegistryCredential, error) {
	registry := apphost.ImageRegistry(image)
	cred, err := s.lookupCredential(projectID, registry)
	if err != nil {
		return nil, fmt.Errorf("read the pull credential for %s: %w", registry, err)
	}
	return cred, nil
}

// lookupCredential answers the internal registry with the project's derived
// credential, and any other registry with the one the project saved.
func (s *AppDeployService) lookupCredential(projectID, registry string) (*apphost.RegistryCredential, error) {
	if s.internal.NamesHost(registry) {
		pull, err := s.internal.PullCredential(projectID)
		if err != nil {
			return nil, err
		}
		return &apphost.RegistryCredential{Username: pull.Username, Password: pull.Password}, nil
	}
	if s.registries == nil {
		return nil, nil
	}
	return s.registries.Lookup(projectID, registry)
}

// errPullAuthChanged fails a deploy whose credential was removed or replaced while it was applied.
var errPullAuthChanged = errors.New("the registry credential was removed or replaced while the app deployed; deploy again")

// confirmPullAuth reads the credential again after the pull secret was
// written: a removal that ran in between deleted the secrets before this one
// existed, so this deploy takes its own copy away.
func (s *AppDeployService) confirmPullAuth(ctx context.Context, projectID, namespace string, used *k8s.RegistryAuth) error {
	if used == nil {
		return nil
	}
	cred, err := s.lookupCredential(projectID, used.Registry)
	if err == nil && cred != nil && cred.Username == used.Username && cred.Password == used.Password {
		return nil
	}
	if err == nil && cred != nil && s.internal.NamesHost(used.Registry) {
		return s.followRotation(ctx, projectID, namespace, used.Registry, cred)
	}
	if delErr := s.runtime.DeleteRegistryPullSecrets(ctx, namespace, used.Registry); delErr != nil {
		return errors.Join(errPullAuthChanged, fmt.Errorf("remove the stale pull secret: %w", delErr))
	}
	if err != nil {
		return fmt.Errorf("read the pull credential for %s: %w", used.Registry, err)
	}
	return errPullAuthChanged
}

// followRotation is a pull password rotated while the deploy ran: the
// platform's credential is never removed, only renewed, so every pull secret
// takes the new one rather than being deleted from under running apps.
func (s *AppDeployService) followRotation(ctx context.Context, projectID, namespace, registry string, cred *apphost.RegistryCredential) error {
	auth := k8s.RegistryAuth{Registry: registry, Username: cred.Username, Password: cred.Password}
	if stale, err := s.runtime.RefreshRegistryPullSecrets(ctx, namespace, projectID, auth); err != nil {
		return fmt.Errorf("the pull credential rotated while the app deployed; these apps still hold the old one: %v: %w", stale, err)
	}
	return nil
}

// publicURL is where a public app is served; an internal service (EXC-525) has none.
func (s *AppDeployService) publicURL(app *apphost.App) (string, error) {
	if app.Internal {
		return "", nil
	}
	return s.render.Route.Public().URL(app.Name, app.ProjectID)
}

func (s *AppDeployService) SetDomainSync(sync func(ctx context.Context, namespace string, app *apphost.App) error) {
	s.domainSync = sync
}

func (s *AppDeployService) DeployApp(ctx context.Context, projectID, appID, actor string) (*apphost.Deploy, error) {
	return s.DeployAppAs(ctx, projectID, appID, apphost.DeployOrigin{Actor: actor})
}

// DeployAppAs rolls the app's current config out, recording who asked and from where.
func (s *AppDeployService) DeployAppAs(ctx context.Context, projectID, appID string, origin apphost.DeployOrigin) (*apphost.Deploy, error) {
	return s.underLease(ctx, projectID, appID, func(app *apphost.App) (*apphost.Deploy, func(), error) {
		return s.rollout(context.WithoutCancel(ctx), app, apphost.ConfigFromApp(app), deployMeta{origin: origin})
	})
}

func (s *AppDeployService) RedeployApp(ctx context.Context, projectID, appID, deployID, actor string) (*apphost.Deploy, error) {
	return s.RedeployAppAs(ctx, projectID, appID, deployID, apphost.DeployOrigin{Actor: actor})
}

// RedeployAppAs rolls a deploy's frozen config out again as a new deploy. It
// never touches the app record — the source deploy's config is what runs,
// even if the app has since been edited. A pinned source runs its digest
// again, so this is also the rollback; the commit stays the source's.
func (s *AppDeployService) RedeployAppAs(ctx context.Context, projectID, appID, deployID string, origin apphost.DeployOrigin) (*apphost.Deploy, error) {
	return s.underLease(ctx, projectID, appID, func(app *apphost.App) (*apphost.Deploy, func(), error) {
		source, err := s.deploys.Get(projectID, appID, deployID)
		if err != nil {
			return nil, nil, fmt.Errorf("look up deploy: %w", err)
		}
		if source == nil {
			return nil, nil, apphost.ErrDeployNotFound
		}
		if err := s.refuseSweptImage(app, source); err != nil {
			return nil, nil, err
		}
		origin.CommitSHA = source.CommitSHA
		meta := deployMeta{origin: origin, imageRef: source.ImageRef, digest: source.Digest, redeployOf: source.ID}
		return s.rollout(context.WithoutCancel(ctx), app, source.Config, meta)
	})
}

// GetDeploy reads one deploy of the app, for a caller polling it until it finishes.
func (s *AppDeployService) GetDeploy(projectID, appID, deployID string) (*apphost.Deploy, error) {
	if _, err := s.lookupApp(projectID, appID); err != nil {
		return nil, err
	}
	deploy, err := s.deploys.Get(projectID, appID, deployID)
	if err != nil {
		return nil, fmt.Errorf("look up deploy: %w", err)
	}
	if deploy == nil {
		return nil, apphost.ErrDeployNotFound
	}
	return deploy, nil
}

// underLease applies a deploy while holding the app's lease, and starts its
// rollout watch only once the lease is released: the watch takes the lease
// again to finish.
func (s *AppDeployService) underLease(ctx context.Context, projectID, appID string,
	apply func(*apphost.App) (*apphost.Deploy, func(), error)) (*apphost.Deploy, error) {
	if err := s.checkStart(ctx, projectID); err != nil {
		return nil, err
	}
	release, err := s.holdAppForDeploy(ctx, projectID, appID)
	if err != nil {
		return nil, err
	}
	app, err := s.lookupApp(projectID, appID)
	if err != nil {
		release()
		return nil, err
	}
	// Once the lease is held the deploy finishes even if the caller hangs up:
	// a disk move inside it must not stop half way.
	deploy, startWatch, err := apply(app)
	release()
	if startWatch != nil {
		startWatch()
	}
	return deploy, err
}

// deployMeta is what a deploy records beside the config it runs: who asked,
// the reference and digest it was pinned from, and the deploy it repeats.
type deployMeta struct {
	origin     apphost.DeployOrigin
	imageRef   string
	digest     string
	redeployOf string
}

// rollout is the deploy engine every deploy and redeploy drives: create the
// record, apply the workload, and watch the rollout. cfg is what actually runs.
func (s *AppDeployService) rollout(ctx context.Context, app *apphost.App, cfg apphost.DeployConfig, meta deployMeta) (*apphost.Deploy, func(), error) {
	cfg, meta, err := s.pinForRollout(ctx, app, cfg, meta)
	if err != nil {
		return nil, nil, err
	}
	planned, err := s.record(ctx, app, cfg, meta)
	if err != nil {
		return nil, nil, err
	}
	return s.apply(ctx, app, planned)
}

// plannedDeploy is a deploy recorded as pending, with what applying it needs.
type plannedDeploy struct {
	deploy   *apphost.Deploy
	cfg      apphost.DeployConfig
	tierType domain.TierType
	tier     config.AppTierConfig
	target   *apphost.App
	routeErr error
}

// record creates the deploy's pending record; nothing reaches the cluster yet.
func (s *AppDeployService) record(ctx context.Context, app *apphost.App, cfg apphost.DeployConfig, meta deployMeta) (*plannedDeploy, error) {
	if err := s.refuseProxy(ctx, app, cfg, meta.origin.Actor); err != nil {
		return nil, err
	}
	tierType, tier, err := s.appTier(ctx, app, cfg.Replicas)
	if err != nil {
		return nil, err
	}
	cfg.Tier = tierType
	// The disk is the app's, not the frozen config's: every deploy mounts the current one.
	target := cfg.ToAppOf(app, app.Name)
	target.Disk = app.Disk

	url, routeErr := s.publicURL(target)
	deploy := &apphost.Deploy{
		ID:        uuid.NewString(),
		AppID:     app.ID,
		ProjectID: app.ProjectID,
		Image:     cfg.Image,
		Spec: apphost.DeploySpec{
			Image:    cfg.Image,
			Env:      apphost.EnvSummaries(cfg.Env),
			Port:     cfg.Port,
			Replicas: cfg.Replicas,
			Resources: apphost.DeployResources{
				CPURequest: tier.CPURequest, CPULimit: tier.CPULimit,
				MemoryRequest: tier.MemoryRequest, MemoryLimit: tier.MemoryLimit,
			},
			URL:     url,
			AppName: app.Name, PreviewOf: app.PreviewOf,
			Disk: app.Disk,
		},
		ImageRef:   meta.imageRef,
		Digest:     meta.digest,
		Source:     meta.origin.Source,
		CommitSHA:  meta.origin.CommitSHA,
		Config:     cfg,
		RedeployOf: meta.redeployOf,
		Kind:       apphost.DeployKindDeploy,
		Status:     apphost.DeployStatusPending,
		CreatedBy:  meta.origin.Actor,
		CreatedAt:  time.Now().UTC(),
	}
	if err := s.deploys.Create(deploy); err != nil {
		return nil, err
	}
	return &plannedDeploy{deploy: deploy, cfg: cfg, tierType: tierType, tier: tier, target: target, routeErr: routeErr}, nil
}

// apply runs a recorded deploy on the cluster: quota, admission, disk and
// workload. It returns the watch to start once the app's lease is released.
// planAndAdmit picks how the deploy reaches traffic, sizes the project's quota for it and checks the cluster
// has room. It returns the name of the Deployment that serves now, which a failure is read from.
func (s *AppDeployService) planAndAdmit(ctx context.Context, planned *plannedDeploy, namespace string) (strategyPlan, string, error) {
	deploy, target := planned.deploy, planned.target
	name := k8s.AppObjectName(target.Name)
	plan, err := s.planStrategy(ctx, deploy, planned.cfg, target, namespace)
	if err != nil {
		return plan, name, err
	}
	name = k8s.AppSlotDeploymentName(target.Name, plan.state.Live)
	if err := s.syncNamespaceQuota(ctx, namespace, target.ProjectID, planned.tierType, planned.tier, plan.twoSlots()); err != nil {
		return plan, name, err
	}
	return plan, name, s.admitSlots(ctx, namespace, deploy, planned.tier, planned.cfg.Replicas, plan.twoSlots())
}

func (s *AppDeployService) apply(ctx context.Context, app *apphost.App, planned *plannedDeploy) (*apphost.Deploy, func(), error) {
	deploy, cfg, tierType, target, routeErr := planned.deploy, planned.cfg, planned.tierType, planned.target, planned.routeErr
	target.Disk = app.Disk
	s.cancelActive(app.ID)
	namespace, err := s.namespaceFor(app.ProjectID)
	if err != nil {
		s.failWithoutWorkload(deploy, err)
		return deploy, nil, nil
	}
	name := k8s.AppObjectName(app.Name)
	if routeErr != nil {
		s.fail(ctx, deploy, routeErr, namespace, name)
		return deploy, nil, nil
	}
	plan, name, err := s.planAndAdmit(ctx, planned, namespace)
	if err != nil {
		s.fail(ctx, deploy, err, namespace, name)
		return deploy, nil, nil
	}
	render := s.render
	render.Limits = s.limits.ForProjectTier(ctx, app.ProjectID, tierType)
	render.EnvRevision = strconv.Itoa(deploy.Revision)
	render.DeployID = deploy.ID
	render.DiskReadWriteOncePod = s.diskReadWriteOncePod(ctx)
	render.FastSwitchProbes = features.Enabled(ctx, s.flags, features.AppDiskPreparedSwitch)
	render.ReusePinnedImages = s.pinningOn(ctx) && cfg.ImagePull == apphost.ImagePullPublic
	if render.PullAuth, err = s.pullAuth(app, cfg.Image); err != nil {
		s.fail(ctx, deploy, err, namespace, name)
		return deploy, nil, nil
	}
	volumes, readDigest, err := s.imageVolumes(ctx, app.ProjectID, cfg.Image)
	if err != nil {
		s.fail(ctx, deploy, err, namespace, name)
		return deploy, nil, nil
	}
	render.ImageVolumes = volumes
	if readDigest != "" && !strings.Contains(cfg.Image, "@") {
		target.Image = apphost.PinImage(cfg.Image, readDigest)
	}
	fitted, err := s.fitDiskToPlan(ctx, namespace, app)
	if errors.Is(err, ErrAppDiskUsageAbovePlan) {
		s.stopOverPlan(ctx, deploy, namespace, name, err)
		return deploy, nil, nil
	}
	if err != nil {
		s.fail(ctx, deploy, err, namespace, name)
		return deploy, nil, nil
	}
	target.Disk = fitted.Disk
	workload, err := k8s.RenderAppWorkload(namespace, target, s.resolver, render)
	if err != nil {
		s.fail(ctx, deploy, err, namespace, name)
		return deploy, nil, nil
	}
	s.recordStrategy(deploy, plan)
	if plan.slots != nil {
		return s.startInSlots(ctx, deploy, slotDeploy{plan: plan, app: app, target: target, workload: workload, render: render, namespace: namespace})
	}
	commit := func(ctx context.Context) error {
		return s.commitWorkload(ctx, app, target, workload, render, namespace)
	}
	prepare := s.preparer(target, workload, namespace)
	if len(cfg.PreDeployCommand) > 0 && cfg.Replicas > 0 {
		return s.startWithPreDeploy(ctx, deploy, preDeployTarget{app: target, render: render}, switchHooks{prepare: prepare, commit: commit, prepares: s.preparesSwitch(ctx, target)}, namespace, name, nil)
	}
	if s.preparesSwitch(ctx, target) {
		return s.startPrepared(ctx, deploy, target, prepare, commit, namespace, name)
	}
	if err := commit(ctx); err != nil {
		s.fail(ctx, deploy, err, namespace, name)
		return deploy, nil, nil
	}
	s.setStatus(deploy, apphost.DeployStatusRolling, "", nil)
	watched := *deploy
	return deploy, func() { s.watch(ctx, watched, namespace, app.Name) }, nil
}

// commitWorkload is the step that switches: it makes the app's disk, applies the
// workload and routes it. Nothing before it changes what the app serves.
func (s *AppDeployService) commitWorkload(ctx context.Context, app, target *apphost.App, workload *k8s.AppWorkload,
	render k8s.AppRenderOptions, namespace string) error {
	if err := s.releaseDiskFromEarlierNames(ctx, namespace, target); err != nil {
		return err
	}
	if err := s.runtime.CreateAppDisk(ctx, namespace, target, s.render.DiskStorageClass, s.diskJobsFor(ctx)); err != nil {
		return fmt.Errorf("create the app's disk: %w", err)
	}
	s.beginGapMeter(ctx, render.DeployID, namespace, k8s.AppObjectName(target.Name), target)
	if err := s.runtime.ApplyAppWorkload(ctx, namespace, workload); err != nil {
		return fmt.Errorf("apply app workload: %w", err)
	}
	if err := s.confirmPullAuth(ctx, app.ProjectID, namespace, render.PullAuth); err != nil {
		return err
	}
	if s.domainSync != nil {
		if err := s.domainSync(ctx, namespace, target); err != nil {
			return fmt.Errorf(errRouteDomains, err)
		}
	}
	s.clearSuspension(app.ProjectID, app.ID)
	return nil
}

// releaseDiskFromEarlierNames stops what a renamed app still runs under an
// earlier name before the new workload is applied: that pod holds the disk,
// and the new one could never mount it while it runs.
func (s *AppDeployService) releaseDiskFromEarlierNames(ctx context.Context, namespace string, app *apphost.App) error {
	if app.Disk == nil {
		return nil
	}
	if err := s.runtime.PruneAppWorkload(ctx, namespace, app.ID, app.Name, s.stopTimeout); err != nil {
		return fmt.Errorf("stop what the app ran under an earlier name, which holds its disk: %w", err)
	}
	return nil
}

// watch waits out the rollout on its own copy of the deploy, so the one handed
// back to the caller is never written while it is being encoded.
func (s *AppDeployService) watch(ctx context.Context, deploy apphost.Deploy, namespace, appName string) {
	s.watchAfter(ctx, deploy, namespace, appName, nil)
}

// watchAfter runs before, when given, inside the watch: a pre-deploy command and
// the switch take as long as they take, so they cannot sit in the deploy request.
// before answers false once it has ended the deploy itself.
func (s *AppDeployService) watchAfter(ctx context.Context, deploy apphost.Deploy, namespace, appName string, before func(context.Context, *apphost.Deploy) bool) {
	s.watchWith(ctx, deploy, namespace, rolloutSteps{waitName: k8s.AppObjectName(appName), appName: appName, before: before})
}

// rolloutSteps are the parts of a watched rollout that differ by how the deploy reaches traffic: the
// Deployment to wait on, what runs first, and how the rollout ends well or badly. Unset steps are the
// rolling update's (EXC-918).
type rolloutSteps struct {
	waitName string
	appName  string
	before   func(context.Context, *apphost.Deploy) bool
	finish   func(context.Context, *apphost.Deploy)
	fail     func(context.Context, *apphost.Deploy, error)
}

func (s *AppDeployService) watchWith(ctx context.Context, deploy apphost.Deploy, namespace string, steps rolloutSteps) {
	name := steps.waitName
	seq, claimed := s.claimWatch(deploy.ID)
	if !claimed {
		s.dropGapMeter(deploy.ID)
		return
	}
	rolloutCtx, cancelCause := context.WithCancelCause(context.WithoutCancel(ctx))
	cancel := func() { cancelCause(nil) }
	entry := &activeRollout{deployID: deploy.ID, revision: deploy.Revision, cancel: cancel, done: make(chan struct{})}
	deploy.Fenced = func() bool { return fenced(rolloutCtx) }
	s.mu.Lock()
	s.active[deploy.AppID] = entry
	s.mu.Unlock()

	timeout := deploy.Config.DeployTimeout(s.timeout)
	s.async(func() {
		defer close(entry.done)
		defer cancel()
		defer s.clearActive(deploy.AppID, entry)
		defer s.keepClaim(deploy.ID, seq, func() { cancelCause(errClaimLost) })()
		if steps.before != nil && !steps.before(rolloutCtx, &deploy) {
			return
		}
		err := s.waitMeasured(rolloutCtx, &deploy, namespace, name, timeout)
		if rolloutCtx.Err() != nil {
			return // superseded; the store would refuse this write anyway
		}
		if err != nil {
			if steps.fail != nil {
				steps.fail(rolloutCtx, &deploy, err)
				return
			}
			s.failRollout(rolloutCtx, &deploy, err, namespace, name)
			return
		}
		if steps.finish != nil {
			steps.finish(rolloutCtx, &deploy)
			return
		}
		s.finishRollout(rolloutCtx, &deploy, namespace, steps.appName)
	})
}

// finishRollout prunes what the app ran under an earlier name, but only while
// holding the app's lease and only if this deploy is still the current one: a
// watch outliving a newer deploy, a pause or a deletion must not delete what
// they made. Without the lease the deploy stays rolling for the sweeper.
func (s *AppDeployService) finishRollout(ctx context.Context, deploy *apphost.Deploy, namespace, appName string) {
	release, err := s.holdAppForDeploy(ctx, deploy.ProjectID, deploy.AppID)
	if err != nil {
		log.Printf("finish deploy %s: %v", deploy.ID, err)
		return
	}
	defer release()
	current, err := s.deploys.Get(deploy.ProjectID, deploy.AppID, deploy.ID)
	if err != nil {
		log.Printf("finish deploy %s: %v", deploy.ID, err)
		return
	}
	if current == nil || !isUnfinished(current.Status) {
		return
	}
	name := k8s.AppObjectName(appName)
	if err := s.runtime.PruneAppWorkload(ctx, namespace, deploy.AppID, appName, s.stopTimeout); err != nil {
		s.fail(ctx, deploy, fmt.Errorf("remove what the app ran under an earlier name: %w", err), namespace, name)
		return
	}
	s.clearStage(deploy)
	s.finish(deploy, apphost.DeployStatusSucceeded, "",
		apphost.StatusAfterDeploy(true, deploy.Config.Replicas, true))
}

func isUnfinished(status string) bool {
	return status == apphost.DeployStatusPending || status == apphost.DeployStatusRolling
}

// ResumeRollouts watches every unfinished deploy this process is not already
// watching and no live replica holds, so a deploy whose watch died with its
// process still ends. The watch runs a full timeout from here: how long the
// process was gone is not the rollout's fault.
func (s *AppDeployService) ResumeRollouts(ctx context.Context) error {
	deploys, err := s.deploys.ListUnfinished()
	if err != nil {
		return fmt.Errorf("list unfinished deploys: %w", err)
	}
	for _, deploy := range deploys {
		if s.claimResume(deploy) {
			s.resume(ctx, deploy)
		}
	}
	return nil
}

// claimResume stops a local watch of an older deploy of the same app, which a
// newer deploy made elsewhere has superseded, and leaves a current one alone.
func (s *AppDeployService) claimResume(deploy *apphost.Deploy) bool {
	s.mu.Lock()
	current, ok := s.active[deploy.AppID]
	if ok && current.revision >= deploy.Revision {
		s.mu.Unlock()
		return false
	}
	if ok {
		delete(s.active, deploy.AppID)
	}
	s.mu.Unlock()
	if ok {
		current.cancel()
	}
	return true
}

func (s *AppDeployService) resume(ctx context.Context, deploy *apphost.Deploy) {
	app, err := s.apps.Get(deploy.ProjectID, deploy.AppID)
	if err != nil {
		log.Printf("resume deploy %s: look up app: %v", deploy.ID, err)
		return
	}
	if app == nil {
		return // deleted; its deploys go with it
	}
	namespace, err := s.namespaceFor(deploy.ProjectID)
	if errors.Is(err, errNoAppNamespace) {
		s.failWithoutWorkload(deploy, err)
		return
	}
	if err != nil {
		log.Printf("resume deploy %s: %v", deploy.ID, err)
		return
	}
	if deploy.Spec.AppName == "" {
		s.finish(deploy, apphost.DeployStatusFailed, "the deploy does not record the name its workload runs under", "")
		return
	}
	if s.resumeSlotDeploy(ctx, deploy, app, namespace) || s.resumePreDeploy(ctx, deploy, namespace) {
		return
	}
	waitName, ok := s.servingWorkloadName(ctx, deploy, app, namespace)
	if !ok {
		return
	}
	s.watchWith(ctx, *deploy, namespace, rolloutSteps{waitName: waitName, appName: deploy.Spec.AppName})
}

// servingWorkloadName is the Deployment a resumed watch waits on: the one that serves, which for an app on its
// second slot is not the name the deploy recorded. A slot read that fails leaves the deploy for the next sweep.
func (s *AppDeployService) servingWorkloadName(ctx context.Context, deploy *apphost.Deploy, app *apphost.App, namespace string) (string, bool) {
	slots, ok := s.runtime.(SlotRuntime)
	if !ok {
		return k8s.AppObjectName(deploy.Spec.AppName), true
	}
	state, err := slots.AppSlotState(ctx, namespace, app)
	if err != nil {
		log.Printf("resume deploy %s: read which copy serves: %v", deploy.ID, err)
		return "", false
	}
	if state.Live != k8s.SlotGreen {
		return k8s.AppObjectName(deploy.Spec.AppName), true
	}
	return k8s.AppSlotDeploymentName(app.Name, state.Live), true
}

// StartRolloutSweeper resumes orphaned rollouts at once and then on a timer,
// while this replica leads, so a watch lost with a crashed replica does not
// wait for the next restart. Returns a function that stops it.
func (s *AppDeployService) StartRolloutSweeper(ctx context.Context, leader LeaderChecker, every time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			s.sweepIfLeader(ctx, leader)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return cancel
}

func (s *AppDeployService) sweepIfLeader(ctx context.Context, leader LeaderChecker) {
	leading, err := leader.IsLeader(ctx)
	if err != nil {
		log.Printf("app rollout sweep: leadership check: %v", err)
		return
	}
	if !leading {
		return
	}
	if err := s.ResumeRollouts(ctx); err != nil {
		log.Printf("app rollout sweep: %v", err)
	} else {
		s.rolloutsResumed.Store(true)
	}
	s.sweepStandbys(ctx)
}

// AppHostingOff says app hosting is off: there are no unfinished deploys to wait for, so the limits sweep
// need not wait for the rollout sweeper that never starts, and apps left behind are not touched.
func (s *AppDeployService) AppHostingOff() {
	s.appHostingOff.Store(true)
	s.rolloutsResumed.Store(true)
}

// RolloutsSettled is whether the unfinished deploys have been looked at once.
func (s *AppDeployService) RolloutsSettled() bool { return s.rolloutsResumed.Load() }

func (s *AppDeployService) cancelActive(appID string) {
	s.mu.Lock()
	prev, ok := s.active[appID]
	if ok {
		delete(s.active, appID)
	}
	s.mu.Unlock()
	if ok {
		prev.cancel()
	}
}

func (s *AppDeployService) clearActive(appID string, entry *activeRollout) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active[appID] == entry {
		delete(s.active, appID)
	}
}

func (s *AppDeployService) ListDeploys(projectID, appID string, limit int) ([]*apphost.Deploy, error) {
	app, err := s.apps.Get(projectID, appID)
	if err != nil {
		return nil, fmt.Errorf("look up app: %w", err)
	}
	if app == nil {
		return nil, apphost.ErrAppNotFound
	}
	deploys, err := s.deploys.ListByApp(projectID, appID, limit)
	if err != nil {
		return nil, err
	}
	if deploys == nil {
		deploys = []*apphost.Deploy{}
	}
	return deploys, nil
}

func (s *AppDeployService) namespaceFor(projectID string) (string, error) {
	inst, err := s.instances.FindByProjectID(projectID)
	if err != nil {
		return "", fmt.Errorf("look up project namespace: %w", err)
	}
	if inst == nil || inst.Namespace == "" {
		return "", errNoAppNamespace
	}
	return inst.Namespace, nil
}

// fail leaves the app ACTIVE while anything, such as the previous version, is
// still serving; only a failure that left nothing serving fails the app.
func (s *AppDeployService) fail(ctx context.Context, deploy *apphost.Deploy, err error, namespace, name string) {
	s.dropGapMeter(deploy.ID)
	s.finish(deploy, apphost.DeployStatusFailed, err.Error(), s.statusAfterFailure(ctx, namespace, name))
}

// failWithoutWorkload handles a deploy that never learnt its namespace: with
// none there is nothing serving, but a lookup that failed says nothing.
func (s *AppDeployService) failWithoutWorkload(deploy *apphost.Deploy, err error) {
	appStatus := ""
	if errors.Is(err, errNoAppNamespace) {
		appStatus = apphost.StatusFailed
	}
	s.finish(deploy, apphost.DeployStatusFailed, err.Error(), appStatus)
}

// statusAfterFailure asks the cluster rather than assuming; when it cannot
// answer, the app's status is left as it is.
func (s *AppDeployService) statusAfterFailure(ctx context.Context, namespace, name string) string {
	available, err := s.runtime.AppAvailableReplicas(ctx, namespace, name)
	if err != nil {
		log.Printf("app %s/%s: read serving replicas: %v", namespace, name, err)
		return ""
	}
	return apphost.StatusAfterDeploy(false, 0, available > 0)
}

// finish records the outcome and the app status it observed together; an
// empty appStatus leaves the app as it is.
func (s *AppDeployService) finish(deploy *apphost.Deploy, status, failureReason, appStatus string) {
	if s.fencedOut(deploy) {
		return
	}
	now := time.Now().UTC()
	deploy.Status = status
	deploy.FailureReason = failureReason
	deploy.FinishedAt = &now
	if err := s.deploys.Finish(deploy.ID, status, failureReason, now, appStatus); err != nil {
		log.Printf("finish deploy %s as %s: %v", deploy.ID, status, err)
	}
}

// Applies only from pending/rolling, so a late write loses instead of
// flipping a terminal status back over.
func (s *AppDeployService) setStatus(deploy *apphost.Deploy, status, failureReason string, finishedAt *time.Time) {
	if s.fencedOut(deploy) {
		return
	}
	deploy.Status = status
	deploy.FailureReason = failureReason
	deploy.FinishedAt = finishedAt
	if err := s.deploys.UpdateStatus(deploy.ID, status, failureReason, finishedAt); err != nil {
		log.Printf("update deploy %s status to %s: %v", deploy.ID, status, err)
	}
}

// AppRestarts reads how often the app's containers restarted and why the
// newest one stopped (EXC-651): a status of ACTIVE does not say so.
func (s *AppDeployService) AppRestarts(ctx context.Context, projectID, appID string) (k8s.AppRestarts, error) {
	if _, err := s.lookupApp(projectID, appID); err != nil {
		return k8s.AppRestarts{}, err
	}
	namespace, err := s.namespaceFor(projectID)
	if errors.Is(err, errNoAppNamespace) {
		return k8s.AppRestarts{}, nil // nothing has run, so nothing restarted
	}
	if err != nil {
		return k8s.AppRestarts{}, err
	}
	return s.runtime.AppRestarts(ctx, namespace, appID)
}

// SetOrgGuard makes every action that starts the app's pods refuse an
// organisation whose owner is abuse-suspended (EXC-843).
func (s *AppDeployService) SetOrgGuard(guard *orgguard.Guard) { s.orgGuard = guard }

// SetContainerGate makes every path that starts a container refuse a limited owner (EXC-899).
func (s *AppDeployService) SetContainerGate(gate *trust.Gate) { s.containerGate = gate }

// SetFreeLimits holds every app this service renders to its plan's limits (EXC-899).
func (s *AppDeployService) SetFreeLimits(limits *freelimits.Resolver) { s.limits = limits }

// routeOptions is the route an app of the project is served with: the platform's,
// plus its plan's WebSocket rule. A plan that cannot be read gets the Free rule.
func (s *AppDeployService) routeOptions(ctx context.Context, projectID string) k8s.AppRouteOptions {
	route := s.render.Route
	limits := s.limits.ForProject(ctx, projectID)
	route.DenyWebSocket, route.EgressBitsPerSecond = limits.DenyWebSocket, limits.EgressBitsPerSecond
	return route
}

// checkStart is what every path that starts a container asks first: the
// suspension of the owner, then the owner's verification.
func (s *AppDeployService) checkStart(ctx context.Context, projectID string) error {
	if err := s.orgGuard.CheckProject(ctx, projectID); err != nil {
		return err
	}
	return s.containerGate.CheckProject(ctx, projectID)
}

// defaultDeployClaimLease is how long a replica's claim on a deploy lives
// unrenewed: a watch renews it every third of that, so a replica that died is
// replaced within it and one that is only busy is never.
const defaultDeployClaimLease = 90 * time.Second

// defaultReleaseWait is how long a stopping replica lets its watches wind down before it gives their claims up.
const defaultReleaseWait = 10 * time.Second

// defaultReplicaID names this process in the claims it holds: the pod name, so a
// restarted container takes back what its earlier self held at once.
func defaultReplicaID() string {
	if host, err := os.Hostname(); err == nil && host != "" {
		return host
	}
	return fmt.Sprintf("replica-%d", time.Now().UnixNano())
}

// SetReplicaID names this replica in the claims it holds on deploys it watches.
func (s *AppDeployService) SetReplicaID(id string) {
	if id != "" {
		s.owner = id
	}
}

// claimWatch takes the deploy for this replica and returns which of its watches now holds the
// claim; false when another replica's lease on it is live (or the claim cannot be made), or this
// replica is stopping, so it leaves the deploy be.
func (s *AppDeployService) claimWatch(deployID string) (uint64, bool) {
	if s.releasing.Load() {
		return 0, false
	}
	s.claimMu.Lock()
	defer s.claimMu.Unlock()
	claimed, err := s.deploys.ClaimWatch(deployID, s.owner, s.claimLease)
	if err != nil {
		log.Printf("deploy %s: claim its watch: %v", deployID, err)
		return 0, false
	}
	if !claimed {
		return 0, false
	}
	s.claimSeq++
	s.claimHolder[deployID] = s.claimSeq
	return s.claimSeq, true
}

// keepClaim renews the claim while the watch runs and gives it up when the
// returned function is called. A claim that was taken over (this replica stalled
// past its lease) ends the watch through onLost: two replicas never both drive
// one deploy.
func (s *AppDeployService) keepClaim(deployID string, seq uint64, onLost func()) func() {
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(s.claimRenew)
		defer ticker.Stop()
		lastRenewed := time.Now()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if s.releasing.Load() {
					return
				}
				claimed, err := s.deploys.ClaimWatch(deployID, s.owner, s.claimLease)
				switch {
				case err == nil && claimed:
					lastRenewed = time.Now()
				case err == nil:
					onLost()
					return
				default:
					log.Printf("deploy %s: renew its claim: %v", deployID, err)
					// Another replica may take the deploy once the lease lapses, so stop first:
					// at the last renewal that could still land in time, with no word from the store.
					if time.Since(lastRenewed)+s.claimRenew >= s.claimLease {
						log.Printf("deploy %s: no renewal for %s, stopping its watch before the lease lapses", deployID, time.Since(lastRenewed).Round(time.Millisecond))
						onLost()
						return
					}
				}
			}
		}
	}()
	return func() {
		close(stop)
		<-done
		s.releaseClaim(deployID, seq)
	}
}

// releaseClaim gives up the claim watch seq holds. A release that fails (a fenced owner's
// connection is often the very thing that broke) is retried in the background, so the deploy is
// not left held until this replica restarts; a stopping replica, which cannot outlive the
// attempt, tries once. Every attempt checks that seq still holds the claim: a claim this replica
// took back since belongs to a newer watch and is not this one's to clear.
func (s *AppDeployService) releaseClaim(deployID string, seq uint64) {
	released, err := s.releaseHeld(deployID, seq)
	if err == nil || released {
		return
	}
	log.Printf("deploy %s: release its claim: %v", deployID, err)
	if s.releasing.Load() {
		return
	}
	go func() {
		for attempt := 0; attempt < releaseRetries && !s.releasing.Load(); attempt++ {
			time.Sleep(s.claimRenew)
			if _, err := s.releaseHeld(deployID, seq); err == nil {
				return
			}
		}
		log.Printf("deploy %s: gave up releasing its claim; the lease will lapse", deployID)
	}()
}

// releaseHeld releases the claim only while seq is the watch that holds it. Under claimMu, so a
// claim being taken back and a stale release never interleave.
func (s *AppDeployService) releaseHeld(deployID string, seq uint64) (bool, error) {
	s.claimMu.Lock()
	defer s.claimMu.Unlock()
	if s.claimHolder[deployID] != seq {
		return false, nil // a newer watch of this replica holds it, or it was released already
	}
	if err := s.deploys.ReleaseWatch(deployID, s.owner); err != nil {
		return false, err
	}
	delete(s.claimHolder, deployID)
	return true, nil
}

// releaseRetries bounds the background retries of a failed release.
const releaseRetries = 30

// ReleaseClaims is what a stopping replica does for the deploys it watches: it
// cancels each watch, waits (up to releaseWait) for it to wind down, and gives the claim
// up only then, so no write of the watch lands after the replica said it let go. Nothing
// renews or takes a claim once it has run.
func (s *AppDeployService) ReleaseClaims() {
	s.releasing.Store(true)
	s.mu.Lock()
	held := make([]*activeRollout, 0, len(s.active))
	for _, entry := range s.active {
		held = append(held, entry)
	}
	s.mu.Unlock()
	for _, entry := range held {
		entry.cancel()
	}
	timer := time.NewTimer(s.releaseWait)
	defer timer.Stop()
	for _, entry := range held {
		select {
		case <-entry.done: // its own wind-down released the claim
		case <-timer.C:
			timer.Reset(0)
			log.Printf("deploy %s: still running at shutdown, releasing its claim anyway", entry.deployID)
		}
		if err := s.deploys.ReleaseWatch(entry.deployID, s.owner); err != nil {
			log.Printf("deploy %s: release its claim at shutdown: %v", entry.deployID, err)
		}
	}
}
