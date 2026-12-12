package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/cfworkers"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/sharedvars"
	"github.com/excalibase/provisioning-poc/internal/sitebuilds"
	"github.com/excalibase/provisioning-poc/internal/sites"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
)

// hostnameSweepInterval spaces the passes that route custom domains whose DNS is now in place.
const hostnameSweepInterval = 2 * time.Minute

// newSitesService builds Sites (EXC-353). Without SITES_ENABLED and a complete
// Cloudflare account it has no publisher, so the API answers "not available"
// and project deletion still refuses to forget sites it cannot remove. Limits
// follow each project's plan (EXC-620).
func newSitesService(cfg config.AppConfig, sqlStore storage.PlatformStore, limits sites.DeployLimiter,
	claimer service.ProjectOperationClaimer, secrets sites.SecretReader, shared sites.SharedReader) *sites.Service {
	origins, ok := sqlStore.(storage.ProjectCorsEditor)
	if !ok {
		log.Fatal("sites: the platform store cannot edit a project's CORS list")
	}
	var publisher sites.Publisher
	// A nil interface, not a nil *Client, so server sites stay off without Cloudflare.
	var outbound sites.OutboundReader
	if cfg.SitesAvailable() {
		client, err := cfworkers.New(cfworkers.Config{
			AccountID: cfg.Sites.AccountID, APIToken: cfg.Sites.APIToken, Namespace: cfg.Sites.DispatchNamespace,
			KVNamespace: cfg.Sites.HostsKVNamespaceID, BaseURL: cfg.Sites.APIURL,
		})
		if err != nil {
			log.Fatalf("sites: %v", err)
		}
		publisher, outbound = client, client
		log.Printf("INFO: sites enabled under %s (dispatch namespace %s)", cfg.Sites.BaseDomain, cfg.Sites.DispatchNamespace)
	}
	store := sites.NewPostgresStore(sqlStore.DB())
	service, err := sites.NewService(store, publisher, origins, sites.Options{
		BaseDomain: cfg.Sites.BaseDomain, Hostnames: store, DeployLimits: limits, CustomDomains: customDomainOptions(cfg),
		Projects: projectGate{instances: sqlStore, claimer: claimer}, Previews: previewStore(cfg, store), MaxPreviews: cfg.Sites.MaxPreviews,
		PreviewsDark: previewsDark(cfg), OrgGuard: newOrgGuard(cfg.ProvisioningReplicas, sqlStore, sqlStore), ContainerGate: newTrustGate(cfg, sqlStore, sqlStore),
		// Server sites keep their code beside the deploy records (EXC-661).
		Flags: cfg.Features(), Code: store, OutboundWorker: cfg.Sites.OutboundWorker, Outbound: outbound, APIBaseURL: siteAPIBaseURL(cfg), Secrets: secrets, Shared: shared,
	})
	if err != nil {
		log.Fatalf("sites: %v", err)
	}
	return service
}

// siteAPIBaseURL is EXCALIBASE_URL for server sites: the public API host, without a trailing slash.
func siteAPIBaseURL(cfg config.AppConfig) string { return strings.TrimRight(cfg.PublicBaseURL, "/") }

// previewStore keeps previews (EXC-660) wherever Sites is offered, flag or not: with sitepreviews
// off none is made, but the held ones are still removed with their site and swept.
func previewStore(cfg config.AppConfig, store *sites.PostgresStore) sites.PreviewStore {
	if !cfg.SitesAvailable() {
		return nil
	}
	return store
}

// previewsDark is sitepreviews off: no new preview is made.
func previewsDark(cfg config.AppConfig) bool {
	return !features.Enabled(context.Background(), cfg.Features(), features.SitePreviews)
}

// previewSweepInterval spaces the passes that remove idle previews and retry failed removals.
const previewSweepInterval = time.Hour

// previewSweepLockID and hostnameSweepLockID lead those sweeps across replicas:
// each removes previews or calls Cloudflare, which N replicas would repeat.
const (
	previewSweepLockID  int64 = 0x6168_0acb_5173_9e01
	hostnameSweepLockID int64 = 0x6168_0acb_5173_9e02
)

// runLeading calls pass every interval while this replica holds the leadership;
// a replica that does not lead skips the pass and tries again next time.
func runLeading(ctx context.Context, leadership *service.Leadership, interval time.Duration, pass func(context.Context)) {
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			leader, err := leadership.IsLeader(ctx)
			if err != nil {
				log.Printf("ERROR sites: sweep leadership: %v", err)
				continue
			}
			if leader {
				pass(ctx)
			}
		}
	}()
}

// startPreviewSweep removes previews idle past their lifetime and finishes removals that failed.
func startPreviewSweep(ctx context.Context, sitesSvc *sites.Service, leadership *service.Leadership) {
	if !sitesSvc.KeepsPreviews() {
		return
	}
	runLeading(ctx, leadership, previewSweepInterval, func(ctx context.Context) {
		if report := sitesSvc.SweepPreviews(ctx); report.Removed > 0 || report.Failed > 0 {
			log.Printf("sites: previews removed=%d failed=%d", report.Removed, report.Failed)
		}
	})
}

// newSiteHandler serves Sites and audits its deploy tokens (EXC-620).
func newSiteHandler(service *sites.Service, sqlStore storage.PlatformStore, members custommw.DeployTokenStanding) *handler.SiteHandler {
	h := handler.NewSiteHandler(service)
	h.SetAuditLog(sqlStore)
	// The same checks the deploy route runs, so Studio and enforcement agree.
	h.SetTokenStanding(members)
	h.SetDomainWriteLimiter(newSiteDomainWriteLimiter())
	h.SetDomainCheckLimiter(newSiteDomainCheckLimiter())
	return h
}

// siteDomainWriteBudget is how many custom domain adds and removes one project
// may make an hour, together: each is Cloudflare calls on the platform's one token.
const siteDomainWriteBudget = 6

func newSiteDomainWriteLimiter() func(http.Handler) http.Handler {
	return custommw.RateLimit(custommw.PerProject, siteDomainWriteBudget, time.Hour)
}

// siteDomainCheckBudget is how many custom domain checks one project may ask
// for an hour: each is a DNS lookup and Cloudflare calls on the platform's one
// token. The sweeper checks waiting domains on its own.
const siteDomainCheckBudget = 30

func newSiteDomainCheckLimiter() func(http.Handler) http.Handler {
	return custommw.RateLimit(custommw.PerProject, siteDomainCheckBudget, time.Hour)
}

// customDomainOptions is the Cloudflare for SaaS zone (EXC-614); nil leaves custom domains off.
func customDomainOptions(cfg config.AppConfig) *sites.CustomDomainOptions {
	if !cfg.SitesCustomDomainsAvailable() {
		return nil
	}
	zone, err := cfworkers.NewZoneClient(cfworkers.ZoneConfig{APIToken: cfg.Sites.APIToken, ZoneID: cfg.Sites.ZoneID})
	if err != nil {
		log.Fatalf("sites: %v", err)
	}
	log.Printf("INFO: site custom domains enabled; customers point a CNAME at %s", cfg.Sites.CustomDomainTarget())
	return &sites.CustomDomainOptions{Zone: zone, Target: cfg.Sites.CustomDomainTarget(),
		ReservedDomains: platformDomains(cfg), MaxOnZone: cfg.Sites.MaxZoneHostnames,
		Resolver: net.DefaultResolver}
}

type projectFinder interface {
	FindByProjectID(projectID string) (*domain.DatabaseInstance, error)
}

// projectGate keeps custom domains of a project scheduled for or under
// deletion off the router, and checks them under the lifecycle lease a
// deletion holds while it unroutes.
type projectGate struct {
	instances projectFinder
	// claimer is the cross-replica lifecycle lease; nil (no platform database) holds nothing.
	claimer service.ProjectOperationClaimer
}

func (g projectGate) HoldProject(ctx context.Context, projectID string) (func(), bool, error) {
	if g.claimer == nil {
		return func() {}, true, nil
	}
	return g.claimer.Claim(ctx, projectID, service.OperationDeploy)
}

func (g projectGate) ProjectServing(_ context.Context, projectID string) (bool, error) {
	instance, err := g.instances.FindByProjectID(projectID)
	if err != nil {
		return false, err
	}
	if instance == nil {
		return true, nil
	}
	return instance.Status != string(domain.StatusPendingDeletion) && !domain.IsDeletionStatus(instance.Status), nil
}

// platformDomains are the install's own domains, which no customer may add as a custom domain.
func platformDomains(cfg config.AppConfig) []string {
	domains := []string{cfg.AppDomain, cfg.DBEndpointDomain}
	for _, raw := range []string{cfg.PublicBaseURL, cfg.StudioURL} {
		if parsed, err := url.Parse(strings.TrimSpace(raw)); err == nil && parsed.Hostname() != "" {
			domains = append(domains, parsed.Hostname())
		}
	}
	return domains
}

// serverSitesSweepInterval is how often server sites are routed or unrouted again.
const serverSitesSweepInterval = 10 * time.Minute

// serverSitesSweepLockID leads the server sites reconcile across replicas.
const serverSitesSweepLockID int64 = 0x6168_0acb_5173_e5a1

// serverSitesReconciler is the part of the sites service the sweep drives.
type serverSitesReconciler interface {
	Available() bool
	ReconcileServerSites(ctx context.Context) error
}

// startServerSitesSweep serves server sites only while their feature is on and
// their egress is filtered, so switching either off stops their code (EXC-661).
// The reconcile writes the route table with no lease of its own, so only the
// leading replica runs it.
func startServerSitesSweep(ctx context.Context, reconciler serverSitesReconciler, sqlStore storage.PlatformStore) {
	runServerSitesSweep(ctx, reconciler, service.NewLeadership(leaderLock(sqlStore, serverSitesSweepLockID)), serverSitesSweepInterval)
}

func runServerSitesSweep(ctx context.Context, reconciler serverSitesReconciler, leadership *service.Leadership, interval time.Duration) {
	if !reconciler.Available() {
		return
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			reconcileServerSitesIfLeading(ctx, reconciler, leadership)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func reconcileServerSitesIfLeading(ctx context.Context, reconciler serverSitesReconciler, leadership *service.Leadership) {
	leader, err := leadership.IsLeader(ctx)
	if err != nil {
		log.Printf("ERROR sites: server sites leadership: %v", err)
		return
	}
	if !leader {
		return
	}
	if err := reconciler.ReconcileServerSites(ctx); err != nil {
		log.Printf("ERROR sites: route server sites for the sitesserver feature: %v", err)
	}
}

// startHostnameSweep routes custom domains once their DNS is in place and drops abandoned ones.
func startHostnameSweep(ctx context.Context, sitesSvc *sites.Service, leadership *service.Leadership) {
	if !sitesSvc.CustomDomainsAvailable() {
		return
	}
	runLeading(ctx, leadership, hostnameSweepInterval, func(ctx context.Context) {
		report := sitesSvc.RefreshPendingHostnames(ctx)
		if report.Activated > 0 || report.Expired > 0 || report.Failed > 0 {
			log.Printf("sites: custom domains checked=%d activated=%d expired=%d failed=%d",
				report.Checked, report.Activated, report.Expired, report.Failed)
		}
	})
}

// siteSecretReader reads the project secrets server sites are bound with; with no vault, none are offered.
// siteSharedReader reads shared variables for server sites. Without a vault it is nil, so a reference fails the publish.
func siteSharedReader(vc vaultclient.VaultClient) sites.SharedReader {
	if vc == nil {
		return nil
	}
	return sharedSiteReader{store: sharedvars.NewReader(vc)}
}

type sharedSiteReader struct{ store *sharedvars.Store }

func (r sharedSiteReader) ResolveShared(projectID, name string) (string, error) {
	value, err := r.store.Get(projectID, name)
	switch {
	case errors.Is(err, sharedvars.ErrNotFound):
		return "", apphost.ErrSharedVariableUnknown
	case err != nil:
		log.Printf("sites: read shared variable %q of project %s: %v", name, projectID, err)
		return "", errors.New("could not read the project's shared variables")
	}
	return value, nil
}

func siteSecretReader(vc vaultclient.VaultClient) sites.SecretReader {
	if vc == nil {
		return nil
	}
	return sitebuilds.NewVaultSecrets(vc)
}
