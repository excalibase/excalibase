package main

import (
	"context"
	"log"
	"net"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/permissions"
	"github.com/excalibase/provisioning-poc/internal/requestmetrics"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

// metricsTable is the platform DB's metrics and alert tables.
type metricsTable interface {
	service.MetricsHistory
	service.AlertStore
}

const (
	metricsSampleLockID   int64 = 0x6d65_7472_6963_7331
	metricsSampleInterval       = time.Minute
)

// wireMetricsHistory keeps alerts in the platform DB and, on Kubernetes or a
// single host, samples every running database, and with
// request targets every graphql and auth pod, into it once a minute on the
// leading replica. The returned stop ends the sampler; with no loop it does nothing.
func wireMetricsHistory(cfg config.AppConfig, sqlStore storage.PlatformStore, k8sClient k8s.KubeClient, metrics *service.MetricsService, alerts *service.AlertingService, requests *service.RequestMetricsService, mail email.Sender) (stop func()) {
	table, ok := sqlStore.(metricsTable)
	if !ok {
		return func() {
			// no sampler was started, so there is nothing to stop
		}
	}
	alerts.SetStore(table)
	sampler := requestSampling(cfg, requests)
	if !metricsLoopRuns(cfg, k8sClient) {
		return func() {
			// no sampler was started, so there is nothing to stop
		}
	}
	metrics.SetHistory(table, alerts)
	metrics.SetOpenToAnyAddress(openToAnyAddress(cfg, sqlStore))
	notifier := adminAlertNotifier(cfg, sqlStore, mail, alerts)
	var checks service.SamplerGroup
	if source, ok := k8sClient.(service.PodPressureSource); ok {
		monitor := service.NewPodPressureMonitor(source, alerts, time.Now)
		if notifier != nil {
			monitor.SetNotifier(notifier)
		}
		checks = append(checks, monitor)
	}
	customers := customerDiskNotices(cfg, sqlStore, alerts, mail)
	metrics.SetDiskNotices(customers)
	if source, ok := k8sClient.(service.DatabaseRestartSource); ok {
		metrics.SetRestartSource(source)
	}
	metrics.SetDatabaseDownWatch(databaseDownWatch(k8sClient, alerts, notifier))
	if archive := walArchiveSampler(cfg, k8sClient, sqlStore, alerts, notifier); archive != nil {
		tellCustomers(archive, customers, sqlStore)
		checks = append(checks, archive)
	}
	if backlog := walBacklogSampler(cfg, k8sClient, sqlStore, alerts, notifier); backlog != nil {
		tellCustomers(backlog, customers, sqlStore)
		checks = append(checks, backlog)
	}
	if expiry := backupExpirySampler(cfg, k8sClient, sqlStore, alerts, notifier); expiry != nil {
		checks = append(checks, expiry)
	}
	meter := netMeterSampler(cfg, sqlStore, k8sClient)
	if meter != nil {
		checks = append(checks, meter)
	}
	detector := behaviourSampler(cfg, sqlStore, behaviourBlindAlert(alerts, notifier))
	if detector != nil {
		checks = append(checks, detector)
	}
	if len(checks) > 0 {
		metrics.SetClusterSampler(checks)
	}
	if sampler != nil {
		metrics.SetRequestSampler(sampler)
	}
	stopWatchdog := startBehaviourWatchdog(cfg, sqlStore, behaviourBlindAlert(alerts, notifier))
	lock := leaderLock(sqlStore, metricsSampleLockID)
	stopSampler := metrics.StartSampler(context.Background(), service.NewLeadership(lock), metricsSampleInterval)
	return func() {
		stopWatchdog()
		stopSampler()
	}
}

// metricsLoopRuns is a single host, where host monitoring and the request charts run, or Kubernetes (EXC-673).
func metricsLoopRuns(cfg config.AppConfig, k8sClient k8s.KubeClient) bool {
	return cfg.HostMetricsAvailable() || k8sClient != nil
}

// databaseDownWatch calls a database with no copy up "down" and tells staff (EXC-1202). A single host has no
// cluster to ask whether a database sleeps.
func databaseDownWatch(k8sClient k8s.KubeClient, alerts *service.AlertingService, notifier service.AlertNotifier) *service.DatabaseDownWatch {
	watch := service.NewDatabaseDownWatch(alerts, service.ClusterState(k8sClient), time.Now)
	if notifier != nil {
		watch.SetNotifier(notifier)
	}
	return watch
}

// wireProjectMarks gives the project reads what the stored row does not say, and hands back the two handlers
// it was given.
func wireProjectMarks(projects *handler.ProvisioningHandler, staff *handler.AdminHandler, console *handler.AdminConsoleHandler,
	replicas *handler.ReplicaHandler, containers *handler.ContainerProjectHandler, suspended handler.SuspendedOrgsLookup, alerts *service.AlertingService) (*handler.ReplicaHandler, *handler.ContainerProjectHandler) {
	projects.SetSuspendedOrgs(suspended)
	projects.SetDatabaseStates(alerts.DatabaseStates)
	staff.SetDatabaseStates(alerts.DatabaseStates)
	console.SetDatabaseStates(alerts.DatabaseStates)
	replicas.SetDatabaseStates(alerts.DatabaseStates)
	if containers != nil {
		containers.SetDatabaseStates(alerts.DatabaseStates)
	}
	return replicas, containers
}

// newRequestMetricsService reads the request_metrics table and scrapes the
// configured targets, every pod behind each name (EXC-656).
func newRequestMetricsService(cfg config.AppConfig, sqlStore storage.PlatformStore, instances storage.InstanceStore) *service.RequestMetricsService {
	table, ok := sqlStore.(service.RequestMetricsStore)
	if !ok {
		return nil
	}
	return service.NewRequestMetricsService(requestmetrics.NewScraper(cfg.RequestMetricsTargets, net.DefaultResolver), table, instances)
}

// requestSampling is the request sample the metrics loop takes: none while
// no target is configured.
func requestSampling(cfg config.AppConfig, requests *service.RequestMetricsService) service.RequestSampler {
	if requests == nil {
		return nil
	}
	if len(cfg.RequestMetricsTargets) == 0 {
		log.Printf("request metrics: REQUEST_METRICS_TARGETS is empty; nothing is scraped")
		return nil
	}
	return requests
}

// metricsEndpointTotals is the running totals table the metrics endpoint reads (EXC-657).
func metricsEndpointTotals(sqlStore any) service.RequestTotalsStore {
	totals, _ := sqlStore.(service.RequestTotalsStore)
	return totals
}

func newMetricsKeysHandler(sqlStore storage.PlatformStore) *handler.MetricsKeysHandler {
	keys, ok := sqlStore.(handler.MetricsKeyStore)
	if !ok {
		return nil
	}
	audit, _ := sqlStore.(interface {
		LogAudit(ctx context.Context, entry *domain.AuditEntry) error
	})
	return handler.NewMetricsKeysHandler(keys, audit)
}

func newMetricsEndpointHandler(sqlStore storage.PlatformStore, totals service.RequestTotalsStore) *handler.MetricsEndpointHandler {
	history, ok := sqlStore.(service.MetricsHistory)
	if !ok {
		return nil
	}
	return handler.NewMetricsEndpointHandler(service.NewMetricsExportService(history, totals))
}

func newRequestMetricsHandler(requests *service.RequestMetricsService) *handler.RequestMetricsHandler {
	if requests == nil {
		return nil
	}
	return handler.NewRequestMetricsHandler(requests)
}

// newQueryStatsHandler reads MySQL digests through the shared project pools.
func newQueryStatsHandler(cfg config.AppConfig, store storage.InstanceStore, provSvc *service.ProvisioningService, pools permissions.ProjectPools, audit auditLogger) *handler.QueryStatsHandler {
	mysqlStats, _ := pools.(service.MySQLStatsOpener)
	stats := service.NewQueryStatsService(store, provSvc, mysqlStats, cfg.Features())
	return handler.NewQueryStatsHandler(stats).WithActivity(service.NewActivityService(stats, cfg.Features()), audit)
}

func newMetricsScrapeLimiter() func(http.Handler) http.Handler {
	return custommw.RateLimit(custommw.PerProjectAndUser, metricsScrapesPerMinute, time.Minute)
}

// metricsScrapesPerMinute is a scrape a second for one key holder on one
// project; the data changes once a minute.
const metricsScrapesPerMinute = 60

// mountMetricsEndpoint serves a project's metrics to its own Prometheus,
// Grafana or Datadog (EXC-657): any member or the project's metrics key reads
// it; only Admins make and revoke keys. Scrapes do not count as project activity.
func mountMetricsEndpoint(r *chi.Mux, sqlStore storage.OrgStore, store storage.InstanceStore, d *handlerDeps) {
	if d.metricsEndpointHandler != nil {
		r.Route("/api/projects/{projectId}/metrics", func(r chi.Router) {
			r.Use(custommw.TenantContext)
			r.Use(auth.RequireAuth)
			r.Use(projectAccess(store, sqlStore, d)...)
			r.Use(d.rlMetricsScrape)
			r.Get("/", d.metricsEndpointHandler.Serve)
		})
	}
	if d.metricsKeysHandler != nil {
		r.Route("/api/projects/{projectId}/metrics-keys", func(r chi.Router) {
			r.Use(custommw.TenantContext)
			r.Use(auth.RequireAuth)
			r.Use(projectAccess(store, sqlStore, d)...)
			r.Use(custommw.RequireProjectRole(domain.OrgRoleAdmin, store, sqlStore))
			d.metricsKeysHandler.Routes(d.rlTokenCreate)(r)
		})
	}
}

// openToAnyAddress reads who may reach a project's database port: on Kubernetes the port's own row and its
// address list, on a single host the operator's choice for the whole server.
func openToAnyAddress(cfg config.AppConfig, sqlStore storage.PlatformStore) service.OpenToAnyAddress {
	endpoints, hasEndpoints := sqlStore.(storage.DatabaseEndpointStore)
	lists, hasLists := sqlStore.(storage.DBSourceAllowListStore)
	return func(ctx context.Context, inst *domain.DatabaseInstance) (bool, error) {
		if inst.DeploymentMode == domain.ModeDocker {
			return cfg.DockerDBPublic, nil
		}
		if !hasEndpoints || !hasLists {
			return false, nil
		}
		endpoint, err := endpoints.GetDatabaseEndpoint(ctx, inst.ProjectID)
		if err != nil || !endpoint.IsPublic() {
			return false, err
		}
		list, err := lists.GetDBSourceAllowList(ctx, inst.ProjectID)
		return err == nil && list.Access != domain.DBSourceAccessListed, err
	}
}
