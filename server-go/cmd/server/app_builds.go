package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/excalibase/provisioning-poc/internal/appbuilds"
	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/appregistry"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/gitprovider"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/sitebuilds"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/trust"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
)

const (
	// appBuildSpoolMaxAge is well past any build's deadline: older entries are a crashed publish's leftovers.
	appBuildSpoolMaxAge = 6 * time.Hour
)

// appBuildArgs are what git builds of apps (EXC-547) need beyond the site builds' own.
type appBuildArgs struct {
	internal *appregistry.Internal
	registry appRegistryParts
	deploys  *service.AppDeployService
	apps     apphost.Store
	limits   sitebuilds.AppLimitsSource
	// platformDB keeps the previews' records and variables.
	platformDB *sql.DB
	// locks is the inner lock pool, where each project's publish lock lives (apphost.PublishLock).
	locks func(key int64) storage.LeaderLock
	// vault holds the values of a preview's own secret variables and their copies for each preview app.
	vault vaultclient.VaultClient
	// previews is what the previews of pull requests need (EXC-660); they are used only while apppreviews is on.
	previews appPreviewArgs
}

// appPreviewArgs are the pieces of the previews of apps that main builds.
type appPreviewArgs struct {
	apps   apppreviews.Apps
	limits apppreviews.Limits
	// gate refuses a limited account; the same gate as the builds' own, so a preview never runs where a build would not.
	gate  *trust.Gate
	route apphost.Route
	// standing refuses a preview of a project that is suspended or going away; required, as a missing one would let a late push outlive its project's stop.
	standing apppreviews.Standing
	// origins is the project's CORS list, where a preview with API access has its address listed; required.
	origins apppreviews.Origins
	// database gives a preview a read-only login to the project's database when an Admin allowed it; nil leaves the setting refused.
	database apppreviews.DatabaseAccess
	// leadership picks the one replica that sweeps idle previews and finishes removals that stopped half way.
	leadership *service.Leadership
}

// appPreviewSweepInterval spaces the passes over idle previews and unfinished removals.
const appPreviewSweepInterval = 15 * time.Minute

// appPreviewSweepLockID leads the previews' sweep across replicas: it removes containers.
const appPreviewSweepLockID int64 = 0x6168_0acb_a99f_6601

// appPreviewSweeper is what the sweep calls (apppreviews.Service).
type appPreviewSweeper interface {
	Sweep(ctx context.Context) apppreviews.SweepReport
}

// runAppPreviewSweep removes idle previews and finishes unfinished removals while this replica leads.
func runAppPreviewSweep(ctx context.Context, sweeper appPreviewSweeper, leadership *service.Leadership, interval time.Duration) {
	runLeading(ctx, leadership, interval, func(ctx context.Context) {
		if report := sweeper.Sweep(ctx); report.Removed > 0 || report.Failed > 0 {
			log.Printf("app previews: removed=%d failed=%d", report.Removed, report.Failed)
		}
	})
}

// appBuildsWanted: the flag on, a registry that issues, and site git builds running in a cluster.
func appBuildsWanted(cfg config.AppConfig, internal *appregistry.Internal) bool {
	return appBuildsFlagOn(cfg) && internal.CanIssue() && siteBuildMode(cfg) == sitebuilds.ModeOn
}

// appBuildsBlocked fails the boot where app builds should run beside site builds in a cluster but the
// registry cannot issue. Site git builds off only say app builds are not offered; a single host, whose
// registry is an install option of its own (init.sh --app-registry), says how to get one.
func appBuildsBlocked(cfg config.AppConfig, internal *appregistry.Internal) error {
	if !appBuildsFlagOn(cfg) || siteBuildMode(cfg) != sitebuilds.ModeOn || internal.CanIssue() || cfg.ProvisionerMode == singleHostMode {
		return nil
	}
	return errors.New("appgitbuilds is on beside site git builds, but the internal registry does not issue: set APP_REGISTRY_HOST, its token key and the vault, or turn the flag off")
}

// appBuildsOffReason says which of appBuildsWanted's conditions a single host with the flag on does not meet.
func appBuildsOffReason(cfg config.AppConfig, internal *appregistry.Internal) string {
	switch {
	case internal.Host() == "":
		return "it has no registry of built images (APP_REGISTRY_HOST); install it with init.sh --app-registry"
	case siteBuildMode(cfg) != sitebuilds.ModeOn:
		return "the site git builds they share are not on here (SITES_GIT_BUILDS_ENABLED and FEATURE_SINGLEHOSTBUILDS)"
	case !internal.CanIssue():
		return "its registry cannot issue pull tokens (APP_REGISTRY_TOKEN_KEY_FILE names no usable key, or the vault is missing)"
	}
	return "a condition of app builds is not met"
}

func appBuildsFlagOn(cfg config.AppConfig) bool {
	return features.Enabled(context.Background(), cfg.Features(), features.AppGitBuilds)
}

// enableAppBuilds wires app builds into the shared queue; call it before the dispatcher runs or the API serves.
func enableAppBuilds(cfg config.AppConfig, host appBuildHost, files gitprovider.FileChecker,
	builds *sitebuilds.Service, dispatcher *sitebuilds.Dispatcher, args appBuildArgs) error {
	if args.registry.client == nil || args.registry.sweeper == nil {
		return errors.New("the internal registry's client and sweeper are not built; app builds have nowhere to push")
	}
	if args.platformDB == nil || args.locks == nil {
		return errors.New("app builds need the platform database: each project's publishes take its lock there")
	}
	if cfg.AppBuild.SpoolPath == "" {
		return errors.New("APP_BUILD_SPOOL_PATH is required: a volume of its own where a publish takes in an image")
	}
	runner, err := host.appRunner(cfg)
	if err != nil {
		return err
	}
	spool, err := appBuildSpool(cfg.AppBuild.SpoolPath)
	if err != nil {
		return err
	}
	publisher := service.NewAppBuildPublisher(args.internal, runner, args.registry.client, args.registry.sweeper,
		apphost.NewPublishLock(args.locks), args.deploys, spool)
	support := sitebuilds.AppSupport{Apps: args.apps, Limits: args.limits, Files: files, Flags: cfg.Features()}
	var previewEnv service.PreviewEnvSync
	if args.previews.route.Domain == "" {
		log.Printf("WARN: the apps have no domain (APP_DOMAIN), so previews of pull requests cannot be served and are off")
	} else {
		previews, err := newAppPreviews(cfg, args)
		if err != nil {
			return err
		}
		support.Previews = previews
		support.Deploys = args.deploys
		support.PreviewSecrets = sitebuilds.NewVaultPreviewSecrets(args.vault)
		support.PreviewDatabase = previews
		previewEnv = newPreviewEnvSyncer(args)
		runAppPreviewSweep(context.Background(), previews, args.previews.leadership, appPreviewSweepInterval)
	}
	builds.EnableApps(support)
	dispatcher.EnableApps(appbuilds.NewRunner(runner), service.NewAppBuildQueuePublisher(publisher, args.apps, previewEnv))
	log.Printf("INFO: app git builds on in %s, sharing the site builds' %d slot(s)", host.place(cfg), cfg.SiteGit.BuildSlots)
	return nil
}

// newAppPreviews keeps the previews of pull requests (EXC-660): their rows, the hidden app each runs in, and its removal
// through the same delete an app's owner has. Every piece is required, and the gate is the builds' own, so a missing one
// stops the boot rather than letting a limited account run a pull request's code.
func newAppPreviews(cfg config.AppConfig, args appBuildArgs) (*apppreviews.Service, error) {
	previews := args.previews
	if args.vault == nil {
		return nil, errors.New("previews of apps need the vault: a preview's own secrets are kept there")
	}
	if previews.apps == nil || previews.limits == nil || args.deploys == nil || previews.gate == nil || previews.leadership == nil || previews.standing == nil || previews.origins == nil {
		return nil, errors.New("previews of apps need the app store, the plan's limits, the deploy service, the trust gate, the project standing, the project's CORS list and a sweep leader: a missing gate would let every account run a pull request's code, and a missing leader would leave idle previews running")
	}
	service := apppreviews.NewService(apppreviews.NewPostgresStore(args.platformDB), previews.apps, args.deploys, previews.limits,
		apppreviews.Options{Route: previews.route, MaxInstall: cfg.AppBuild.MaxPreviews, Gate: previews.gate, Standing: previews.standing, Origins: previews.origins,
			Database: previews.database, Forget: newPreviewEnvSyncer(args),
			Setting:  sitebuilds.NewPreviewVariables(sitebuilds.NewPostgresStore(args.platformDB)),
			Lifetime: time.Duration(cfg.AppBuild.PreviewTTLDays) * 24 * time.Hour})
	// An app's previews refer to it, so deleting the app removes them first.
	args.deploys.SetPreviewRemover(service)
	return service, nil
}

// newPreviewEnvSyncer gives a preview its variables and, when the app's Admin allowed it, a read-only database login.
func newPreviewEnvSyncer(args appBuildArgs) *apppreviews.EnvSyncer {
	settings := sitebuilds.NewPreviewVariables(sitebuilds.NewPostgresStore(args.platformDB))
	return apppreviews.NewEnvSyncer(settings, args.vault, args.apps).WithDatabase(args.previews.database, settings).WithNetwork(args.deploys)
}

// appBuildOptions share the site builds' slots, priority class and helper images; only the namespace and builders are the apps' own.
// The site builds' namespace is named so the runner can refuse to share it.
func appBuildOptions(cfg config.AppConfig) k8s.AppBuildOptions {
	return k8s.AppBuildOptions{
		Namespace: cfg.AppBuild.Namespace, SiteBuildNamespace: cfg.SiteGit.BuildNamespace,
		RuntimeClass: cfg.AppRuntimeClass, PriorityClass: cfg.SiteGit.PriorityClass,
		Slots: cfg.SiteGit.BuildSlots, PrepareImage: cfg.SiteGit.PrepareImage,
		ToolImage:     sitebuilds.NodeImage(cfg.SiteGit.NodeImage, sitebuilds.DefaultNodeVersion),
		BuildKitImage: cfg.AppBuild.BuildKitImage, BuilderImage: cfg.AppBuild.BuilderImage, RunImage: cfg.AppBuild.RunImage,
		CraneImage: cfg.AppBuild.CraneImage, ExtraDenyCIDRs: cfg.BuildEgressExtraDenyCIDRs,
	}
}

// verifyAppBuildCluster refuses to start app builds without their namespace and the sandbox RuntimeClass.
func verifyAppBuildCluster(cfg config.AppConfig, client *k8s.Client) error {
	return verifyBuildCluster(client, cfg.AppBuild.Namespace,
		"(APP_BUILD_NAMESPACE) does not exist; the chart creates it and the builder's Role with features.appGitBuilds", cfg.AppRuntimeClass)
}

// appBuildSpool makes the spool a plain 0700 directory and clears what a crashed publish left there long ago.
func appBuildSpool(dir string) (string, error) {
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("the app build spool %q must be an absolute path", dir)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("make the app build spool: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", fmt.Errorf("read the app build spool: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("the app build spool %s must be a directory, not a link or a file", dir)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", fmt.Errorf("restrict the app build spool: %w", err)
	}
	sweepSpool(dir)
	return dir, nil
}

func sweepSpool(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		log.Printf("WARN: app build spool: read %s: %v", dir, err)
		return
	}
	cutoff := time.Now().Add(-appBuildSpoolMaxAge)
	for _, entry := range entries {
		sweepSpoolEntry(dir, entry, cutoff)
	}
}

// sweepSpoolEntry removes one leftover older than cutoff.
func sweepSpoolEntry(dir string, entry fs.DirEntry, cutoff time.Time) {
	info, err := entry.Info()
	if err != nil {
		log.Printf("WARN: app build spool: read %s: %v", entry.Name(), err)
		return
	}
	if info.ModTime().After(cutoff) {
		return
	}
	if err := os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil {
		log.Printf("WARN: app build spool: remove %s: %v", entry.Name(), err)
	}
}

// projectCorsList is the platform store as the previews' CORS list (it edits origins and lists their owners), or nil when
// it cannot; previews of apps then refuse to boot.
func projectCorsList(sqlStore storage.PlatformStore) apppreviews.Origins {
	origins, ok := sqlStore.(apppreviews.Origins)
	if !ok {
		return nil
	}
	return origins
}
