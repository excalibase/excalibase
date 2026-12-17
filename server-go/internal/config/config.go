package config

import (
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/behaviour"
	"github.com/excalibase/provisioning-poc/internal/clientaddr"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/imageref"
	"github.com/excalibase/provisioning-poc/internal/natsauth"
	"github.com/excalibase/provisioning-poc/internal/scheduler"
)

var errDockerCloudUnsupported = errors.New(
	"PROVISIONER_MODE=docker is single-tenant only; DEPLOYMENT_MODE=cloud (multi-tenant) is not supported on the docker provisioner — use k8s for multi-tenant")

type AppConfig struct {
	Port          string
	StoragePath   string
	LogLevel      string
	PlatformDBURL string
	// MigrationsAtBoot: the server runs the platform migrations when it starts.
	// The Helm chart turns it off on upgrade and runs `migrate` in a pre-upgrade
	// Job instead, so a bad migration stops the release before any pod changes.
	MigrationsAtBoot bool
	NatsURL          string
	// NATS bus identity (EXC-324): this service's own credential.
	NatsUser         string
	NatsPassword     string
	NatsCDCStream    string
	CORSOrigins      []string
	WatcherChartPath string
	// WatcherImage is the pinned reference every tenant watcher runs,
	// e.g. excalibase/excalibase-watcher-go:1.0.0@sha256:… (EXC-346).
	WatcherImage string
	// DocumentDBWatcherImage is the pinned watcher a DocumentDB project's
	// document watcher runs (EXC-929): a release that knows document mode.
	DocumentDBWatcherImage string
	// WatcherNatsURL and DockerCDCNetwork are where a single host's watchers
	// reach NATS (EXC-612): its URL on the bus network, and that network.
	WatcherNatsURL   string
	DockerCDCNetwork string
	DenoRuntimeURL   string
	// DenoRuntimeURLEnv is what the operator named as the runtime, empty when nothing; a single host has none unless it does (EXC-965).
	DenoRuntimeURLEnv string
	DenoRuntimeSecret string
	DenoNamespace     string
	DenoRuntimeImage  string
	// DenoProvisioningURL is provisioning's in-cluster address a project's
	// function runtime calls for ctx.storage (EXC-518).
	DenoProvisioningURL string
	// FunctionCallerContainer is provisioning's own container, which joins each project's
	// function runtime network on a single host (FUNCTION_CALLER_CONTAINER, EXC-965).
	FunctionCallerContainer string
	VaultURL                string
	VaultPAT                string
	// VaultUnseal is how the in-process vault unseals at boot; main loads and
	// validates it with LoadVaultUnseal (EXC-485).
	VaultUnseal VaultUnseal
	// BootstrapServicePermissions is the capability list of the svc-bootstrap
	// token; the token itself is read by main at adoption (EXC-485).
	BootstrapServicePermissions []string
	DeploymentMode              string // "selfhosted" (default) or "cloud"
	PublicBaseURL               string // base URL for function invoke + SDK snippets, e.g. https://api.excalibase.io
	MCPDataPlaneURL             string // where test_api_request reaches the data plane; empty turns it off
	// AdminHost is the hostname the operator console is served at (EXC-757): /api/admin answers there
	// and nowhere else. With the Access team and AUD set too, every request on that host must carry a
	// valid Cloudflare Access assertion, so a forged Host header sent straight to the origin gets nothing.
	AdminHost string
	// TriageOwnerRefKey keys the owner reference the abuse triage agent reads (EXC-756); required while behaviour review is on.
	TriageOwnerRefKey     string
	AdminAccessTeamDomain string
	AdminAccessAud        string
	AdminGitHub           AdminGitHubApp
	StudioURL             string // Studio origin that emailed verification and reset links open
	// InsecureCookies (STUDIO_INSECURE_COOKIES=true) drops the __Host- prefix and Secure flag
	// from Studio's cookies so a plain-http install on a LAN address can sign in. Never on https.
	InsecureCookies bool
	// SigningKeyAccessTTL is the longest an access token the platform key signed lives; it must match auth's ACCESS_TTL.
	// A retired key stays published this long (EXC-17).
	SigningKeyAccessTTL time.Duration
	AuthInternalURL     string // excalibase-auth inside the platform network; SDK key management calls it
	RegistrationMode    string // "open" (default) or "invite" — invite closes open studio signup
	// PublicPort serves the edge only; Port serves in-cluster callers and
	// never believes X-Forwarded-For.
	PublicPort string
	// TrustedProxyCIDRs are the peers whose X-Forwarded-For the public
	// listener believes (the edge).
	TrustedProxyCIDRs []*net.IPNet

	// JWTRequireAud gates the end-user JWT audience check (EXC-11). On by
	// default; set JWT_REQUIRE_AUD=false only for a phased rollout where
	// older tokens without an aud claim are still in circulation.
	JWTRequireAud bool
	// JWTAudPrefix is prepended to the project id to form the audience each
	// per-project token must carry, e.g. "excalibase:proj_p1". Must match
	// the auth service's AUTH_AUD_PREFIX.
	JWTAudPrefix string

	// K8s client connection — priority: remote API > kubeconfig path > env KUBECONFIG > in-cluster > ~/.kube/config
	KubeconfigPath         string // explicit kubeconfig file
	KubeAPIURL             string // remote API server URL (for out-of-cluster platform deployments)
	KubeBearerToken        string // ServiceAccount token for remote API
	KubeCACert             string // PEM-encoded CA cert for remote API TLS
	KubeInsecureSkipVerify bool   // disable TLS verification (dev only)

	// Who provisioning binds, in each project namespace it creates, to the
	// tenant ClusterRole it holds nowhere else. No defaults: unset refuses
	// project namespaces rather than creating ones it cannot manage.
	ProjectNamespaceRole       string
	ProvisioningServiceAccount string
	PodNamespace               string

	// SES + R2 are read directly from K8s secrets at startup; see main.go.
	// We only carry the public-facing knobs (URLs, default From) in config
	// so per-deployment overrides don't require touching the secret.
	EmailFromAddress              string
	EmailFromName                 string
	SESFrom, ResendFrom, SMTPFrom EmailFrom
	// SupportEmail is where a suspended account holder appeals; AcceptableUseURL
	// is the policy page their mail links to, one anchor per rule (EXC-841).
	SupportEmail     string
	AcceptableUseURL string
	EmailProductName string
	EmailReplyTo     string
	StoragePublicURL string
	// S3PublicURL is where S3 clients reach the S3 gateway (EXC-630), e.g.
	// https://s3.example.com; Studio shows it with every key.
	S3PublicURL string

	// LokiURL points at the cluster's Loki HTTP endpoint. When set, the
	// admin /logs endpoint proxies queries to Loki and the per-project
	// /logs endpoint uses Loki instead of kubectl-exec tail (which hangs
	// on busy minikube clusters and only sees logs since pod start).
	LokiURL string

	// LogForwarderToken is the shared token the log-forwarder pod pulls
	// batches with (EXC-658); empty refuses every pull.
	LogForwarderToken string

	// RequestMetricsTargets are scraped for the request charts (EXC-656).
	RequestMetricsTargets []string

	// DBEdgeAddresses are the public IPs databases' public ports answer on
	// (DB_EDGE_ADDRESSES, EXC-924). Only a drop addressed to one of them is
	// credited to the database holding the port; none listed, none credited.
	DBEdgeAddresses []string
	// DBIsolation moves a database under attack to its own address (EXC-921).
	DBIsolation DBIsolation
	// DBGuardAuto is the automatic ban detector's setting (EXC-923); the Loki and cilium settings decide whether it is offered.
	DBGuardAuto DBGuardAuto
	// DBIPv6 gives each public database an IPv6 address of its own (EXC-925).
	DBIPv6 DBIPv6
	// HostMetrics is where single-host monitoring reads (EXC-670).
	HostMetrics HostMetrics
	// NetMeter is where per-app network metering reads the kubelet (EXC-844).
	NetMeter NetMeter
	// Behaviour holds the thresholds of behaviour review (EXC-844).
	Behaviour behaviour.Config
	// BehaviourErr is what is wrong with the BEHAVIOUR_* settings; Validate refuses it while the flag is on.
	BehaviourErr error
	// HostLogs is a single host's stored log search (EXC-672).
	HostLogs HostLogs

	// FnEgressDefaultHosts is the operator-level outbound allowlist every
	// project's edge functions get in addition to their own setting:
	// comma-separated host, host:port or "*.suffix" entries in Deno
	// net-permission form. Empty (default) = projects start with no egress.
	// Parsed by edgefn.ParseEgressHostList; a malformed list stops the server.
	FnEgressDefaultHosts string

	// PromURL points at the cluster's Prometheus query endpoint. Used by
	// the admin handler to enrich the project list with live CPU + memory.
	// Optional — when empty, admin/projects responses omit usage fields.
	PromURL string

	// CapacityHeadroomPercent is the % of node Allocatable held back as OUR cushion for burst, monitoring
	// agent growth and pod restarts (Allocatable already excludes kube- and system-reserved). Default 15;
	// 0 plans against full Allocatable.
	CapacityHeadroomPercent int
	ServerlessIdleMinutes   int // a serverless database sleeps after this many minutes without client work (EXC-995)

	// Provisioner selection — "k8s" (default) or "docker". When "docker",
	// databases are provisioned as containers on the Docker daemon instead
	// of CNPG clusters on Kubernetes.
	ProvisionerMode string
	// DockerDBPublic exposes provisioned DB container ports on 0.0.0.0 (host's
	// network interface) instead of 127.0.0.1. Default false = loopback only:
	// the DB is reachable by the app internally but not from the LAN/internet.
	// Set true only when the customer needs to connect external clients directly.
	DockerDBPublic  bool
	DockerNetwork   string // user-defined docker network for provisioned DB containers
	DockerHost      string // explicit Docker URI; empty → env → unix socket
	DockerCertPath  string // TLS certificate directory (ca.pem, cert.pem, key.pem)
	DockerTLSVerify bool
	// HostFirewallContainer is the host firewall container the provisioner asks about; empty where there is none
	// (rootless Podman runs the engine socket as uid 0 and has no host firewall).
	HostFirewallContainer string

	// RestoreReadyTimeout bounds how long a restore waits for the recovered
	// database to be observed ready before it gives up and compensates.
	RestoreReadyTimeout time.Duration

	// PauseTimeout bounds each observed wait inside a pause: the pre-pause
	// backup finishing and the project's database stopping.
	PauseTimeout time.Duration

	// DeployWait bounds POST .../deploy?wait=true. The edge's server timeout
	// on that route must be longer (EXC-571).
	DeployWait time.Duration

	// ShutdownTimeout is how long a stopping pod lets in-flight requests
	// finish before it cuts them. The chart's terminationGracePeriodSeconds
	// must be longer, or the kubelet kills the pod first.
	ShutdownTimeout time.Duration

	// ShutdownDrainDelay is how long a stopping pod keeps serving after /readyz
	// fails, so the Service and the edge drop it before its listeners close.
	// The chart's terminationGracePeriodSeconds must exceed this plus
	// ShutdownTimeout. Default 5s on Kubernetes, 0 on a single host, where no
	// load balancer follows readiness.
	ShutdownDrainDelay time.Duration

	// PlatformDBMaxConns is the platform database pool size. See the
	// arithmetic on MinPlatformDBMaxConns and in OPERATOR.md.
	PlatformDBMaxConns int
	// ProvisioningReplicas is how many provisioning pods share the platform
	// database (the chart's replicaCount; 1 on a single host). The boot check on
	// the database's connection limit counts one more for a rollout's surge pod.
	ProvisioningReplicas int

	// SchedulerEnabled runs the function scheduler: the per-project sweep
	// that drains deferred tasks and enqueues due cron jobs.
	// EXCALIBASE_SCHEDULER_ENABLED=false leaves it off (operators running
	// the worker out of process don't want a replica competing for claims).
	SchedulerEnabled bool
	// DueWorkEnabled runs function tasks, function cron and scheduled backups
	// from the shared due-work table (EXC-424) instead of the per-project sweep
	// and the per-replica backup cron. Off keeps those, so the cutover is one
	// switch; the table is kept current either way.
	// EXCALIBASE_DUE_WORK_ENABLED.
	DueWorkEnabled bool
	// SchedulerPollInterval is the task-queue cadence
	// (EXCALIBASE_SCHEDULER_POLL_MS) and SchedulerCronInterval the cron
	// registry cadence (EXCALIBASE_CRON_POLL_MS).
	SchedulerPollInterval time.Duration
	SchedulerCronInterval time.Duration

	// Scheduler limits. Every row the sweep reads was written by a tenant,
	// so these are the platform's bounds on what a tenant's rows may cost:
	// rows claimed per tick, invocations in flight per project and per
	// replica, args size, retry budget, the finest cron cadence honoured and
	// how many cron rows one project may have walked per tick.
	SchedulerBatch              int
	SchedulerProjectConcurrency int
	SchedulerGlobalConcurrency  int
	SchedulerMaxArgsBytes       int
	SchedulerMaxAttempts        int
	CronMinInterval             time.Duration
	CronMaxJobsPerProject       int
	// SchedulerProjectTimeout bounds one project's whole sweep. A tenant owns
	// its database and can make any statement there hang; this is what keeps
	// that cost to the one tenant instead of the whole scheduler.
	SchedulerProjectTimeout time.Duration
	// SchedulerClaimLease is how long a claimed task may stay 'running'
	// before the sweep treats the claim as abandoned and puts the row back.
	// Must outlast one invocation.
	SchedulerClaimLease time.Duration

	// Project database pooling. Each cached tenant pool costs connections on
	// that tenant's database and file descriptors here, so both the pool size
	// and the number of cached pools are bounded.
	ProjectDBMaxOpenConns int
	ProjectDBMaxPools     int
	// ProjectDBStatementTimeout and ProjectDBLockTimeout are the server-side
	// bounds set on every tenant connection the platform opens. Abandoning a
	// statement client-side leaves it running on the tenant's server; these
	// are the bounds the tenant cannot outlast.
	ProjectDBStatementTimeout time.Duration
	ProjectDBLockTimeout      time.Duration
	// SQLLockTimeout and SQLLockRetries bound how long SQL run from Studio or
	// MCP waits for a lock before it says the table is busy (EXC-934).
	SQLLockTimeout time.Duration
	SQLLockRetries int

	// WALArchiveAlertAfter is how long a database's WAL archiving may fail
	// before the platform raises an alert (EXC-784).
	WALArchiveAlertAfter time.Duration

	// BackupRecordSyncInterval is how often the leading replica copies the
	// operator's backups into backup_records, and BackupRecordSyncLookback how
	// far back each pass looks after a project's first (EXC-898).
	BackupRecordSyncInterval time.Duration
	BackupRecordSyncLookback time.Duration

	// RoleCertAlertAfter is how long a project's role certificate renewal or
	// watcher restart may fail before the platform raises an alert (EXC-887).
	RoleCertAlertAfter time.Duration

	// AutoMigrate applies a bundle's declared schema to the project database
	// at deploy time. EXCALIBASE_AUTO_MIGRATE=false defers it to an explicit
	// POST /api/projects/{projectId}/schema/apply.
	AutoMigrate bool

	// Provider selection. A provider named here must arrive with the
	// settings it needs; the boot-time wiring check refuses a deployment
	// that names one and leaves it half-configured.
	//
	// EmailProvider is what the operator named: "ses", "resend", "smtp" or "noop".
	// Empty means unset — the sender falls back to SES if its credentials
	// happen to be there, and to a no-op sender otherwise. Naming a
	// provider is what makes its settings required at boot.
	EmailProvider       string
	SESAccessKeyID      string
	SESSecretAccessKey  string
	SESRegion           string
	SESConfigurationSet string
	ResendAPIKey        string
	// SMTP relay for self-hosted installs. SMTPPort 0 picks the port of the
	// TLS mode (587 starttls, 465 tls, 25 none); SMTPPassword comes from a Secret.
	SMTPHost     string
	SMTPPort     int
	SMTPTLS      string
	SMTPUsername string
	SMTPPassword string
	SMTPCAFile   string

	// The platform's object-store key (R2/S3-compatible): the backup store
	// when BACKUP_DEFAULT_* is not given. Customer files never use it; they
	// have FileStorage.
	R2AccessKeyID     string
	R2SecretAccessKey string
	R2Endpoint        string
	R2Bucket          string
	R2Region          string

	// FileStorage is where customer files live: their own bucket and key.
	FileStorage FileStorageConfig

	// Backup destination defaults. They fall back to the object-storage
	// credentials, which is how a single-bucket deployment is configured.
	BackupAccessKeyID     string
	BackupSecretAccessKey string
	BackupEndpoint        string
	BackupBucket          string
	BackupRegion          string
	// BackupCredentialsProvider mints Kubernetes projects' temporary
	// object-store credentials: "r2" (Cloudflare R2 local signing) or "sts"
	// (MinIO AssumeRole). Required in Kubernetes mode when backups are
	// configured; the backup key itself never enters a tenant namespace.
	BackupCredentialsProvider string
	// BackupCredentialsTTL is a project credential's lifetime; it is renewed
	// at half-life, every BackupCredentialsRenewInterval.
	BackupCredentialsTTL           time.Duration
	BackupCredentialsRenewInterval time.Duration

	// FnReplayEnabled re-deploys a project's functions when its runtime
	// reports a new boot id; FnReplayPollInterval is how often that is
	// checked.
	FnReplayEnabled      bool
	FnReplayPollInterval time.Duration
	// LoginAccountFailureCap is how many failed Studio sign-ins one account takes
	// per 15 minutes, from all addresses together, before it refuses every attempt.
	LoginAccountFailureCap int
	// Public database endpoints (EXC-410). DBEndpointDomain is the suffix a
	// customer's endpoint name hangs off — they dial
	// <projectId>.<DBEndpointDomain>:<port> — and empty means the platform
	// offers no public endpoints at all, so the API refuses to enable one
	// rather than handing out a name nothing resolves. DBEndpointPorts is
	// the window ports are allocated randomly from,
	// DBEndpointPortQuarantine how long a freed one is held back before it
	// can be reissued, and DBEndpointSharedIPKey the MetalLB sharing key
	// that puts every project's Service on the one public address.
	DBEndpointDomain         string
	DBEndpointPorts          domain.PortRange
	DBEndpointPortQuarantine time.Duration
	DBEndpointSharedIPKey    string
	// DBEdgeDatapath names the datapath that serves the public database
	// Services: "cilium" or empty (EXC-923). Only a Cilium datapath reads a
	// loadBalancerSourceRanges deny list as one.
	DBEdgeDatapath string

	// AutoPauseEnabled runs the hourly idle-pause sweep (EXC-280): projects on
	// tiers with autoPauseAfterDays > 0 are warned at N-1 idle days and paused
	// at N. EXCALIBASE_AUTOPAUSE_ENABLED overrides; defaults on in cloud mode,
	// off self-hosted (a single operator owns their own projects).
	AutoPauseEnabled bool
	// AutoPauseInterval is how often the idle sweep runs
	// (EXCALIBASE_AUTOPAUSE_INTERVAL, default hourly).
	AutoPauseInterval time.Duration
	// StuckRetryAfter is how long a project sits in PAUSING or RESUMING, its
	// row unwritten, before the sweep retries the operation
	// (EXCALIBASE_STUCK_RETRY_AFTER, default twice the pause timeout, EXC-590).
	StuckRetryAfter time.Duration
	// SelfHealAlertAfter is how many failed automatic attempts of one
	// operation alert the platform admins (EXCALIBASE_SELFHEAL_ALERT_AFTER,
	// default 5, EXC-873).
	SelfHealAlertAfter int
	// Trust is the limited trial's settings (EXC-899).
	Trust TrustConfig
	// Credits is the sign-up credit's settings (EXC-866).
	Credits CreditsConfig
	// PlanBudget is the plan table of the CPU/RAM budget (EXC-901).
	PlanBudget PlanBudgetConfig
	// CreditMeter is the price table and free allowances of usage metering (EXC-866).
	CreditMeter CreditMeterConfig
	// FreeLimits is each plan's egress cap and WebSocket rule behind FEATURE_FREELIMITS (EXC-899).
	FreeLimits FreeLimitsConfig

	// DocumentDBEnabled is whether this installation runs the DocumentDB
	// gateway plugin (chart value documentdb.enabled). Off unless set to
	// "true": a DocumentDB project is refused rather than left to fail (EXC-394).
	DocumentDBEnabled bool
	// MySQLEnabled is whether the MOCO operator is installed (chart value
	// mysql.enabled). Off unless "true"; the chart grants MOCO rights only then.
	MySQLEnabled bool
	// AppHostingEnabled mounts the customer-application routes (EXC-377).
	// App hosting is built incrementally on main and must stay unreachable in
	// any install until the epic is finished, so it defaults off; only the
	// exact value "true" turns it on.
	AppHostingEnabled bool
	// SitesEnabled offers Sites (EXC-353) when the Cloudflare settings in Sites are complete too.
	SitesEnabled bool
	Sites        SitesConfig
	// SitesGitBuildsEnabled offers git builds of sites (EXC-354) where Sites itself is offered.
	SitesGitBuildsEnabled bool
	SiteGit               SiteGitConfig
	// AppBuild is where git builds of apps run (EXC-547).
	AppBuild AppBuildConfig
	// Standby is how long a blue-green switch keeps the old copies warm (EXC-918).
	Standby StandbyConfig
	// DarkFeatures are the features shipped dark that this install turned on
	// (EXC-554); feature code asks Features(), never this list.
	DarkFeatures []features.Feature
	// SignupsPerHour is how many accounts one network (a /24, or an IPv6 /64) may open per hour (EXC-755).
	SignupsPerHour int
	// CrashLoop is the crash-loop guard's threshold and exemptions (EXC-839).
	CrashLoop CrashLoopConfig
	// LogRetention is how long Loki keeps each plan's project logs (EXC-659).
	LogRetention LogRetention
	// AppRuntimeClass names the sandbox RuntimeClass every app pod runs under.
	AppRuntimeClass string

	// AppEgressExtraDenyCIDRs are off-cluster ranges denied to apps beyond the fixed private list.
	AppEgressExtraDenyCIDRs []string

	// AppTmpPercent sizes an app pod's scratch /tmp, in memory, as a percent of
	// its memory limit. The root filesystem is read-only.
	AppTmpPercent int

	// NodeFailureTolerationSeconds is how long an app pod stays on a node that is not
	// ready or unreachable before it is evicted (NODE_FAILURE_TOLERATION_SECONDS, default 30;
	// 0 keeps the cluster's 300s). The platform chart sets the same value for its own pods.
	NodeFailureTolerationSeconds int

	// SnapshotSpoolPath is where a DocumentDB export stages each file (SNAPSHOT_SPOOL_PATH),
	// under the storage volume by default. SnapshotSpoolMaxBytes caps what all exports hold
	// there at once (SNAPSHOT_SPOOL_MAX_BYTES).
	SnapshotSpoolPath     string
	SnapshotSpoolMaxBytes int64

	// BuildEgressExtraDenyCIDRs are off-cluster ranges denied to git builds of sites and apps.
	// Builds run untrusted code, so this list never falls back to the apps' list.
	BuildEgressExtraDenyCIDRs []string

	// AppDomain is the parent of every app hostname: <app>-<project>.<AppDomain>.
	AppDomain       string
	AppIngressClass string
	// AppIngressFromNamespace and AppIngressFromLabels select the only pods an app accepts traffic from.
	AppIngressFromNamespace string
	AppIngressFromLabels    map[string]string

	// The public edge's pods: a workload calling a public platform host lands on them (EXC-558).
	EdgeNamespace string
	EdgePodLabels map[string]string
	EdgePodPorts  []int
	EdgeNodes     EdgeNodes
	// FunctionEgressPolicy fences function runtimes by address and port ("networkpolicy") or by host name ("cilium").
	FunctionEgressPolicy string

	// TenantStorageClass is the StorageClass a project's database runs on when
	// its request names none; empty is the cluster's default StorageClass.
	// TenantStorageClasses are the further classes a request may name.
	TenantStorageClass   string
	TenantStorageClasses []string
	// AppDiskStorageClass is the class app disks are claimed on (APP_DISK_STORAGE_CLASS); empty is
	// TenantStorageClass. When set it must mount noexec, nosuid and nodev (EXC-844), which boot checks.
	AppDiskStorageClass string
	// AppDiskGVisorVerified (APP_DISK_NOEXEC_GVISOR_VERIFIED) is the operator's word that a
	// noexec app-disk class holds under the sandbox runtime; without it the class is refused under gVisor.
	AppDiskGVisorVerified bool
	// TenantStorageRequireSized: tenant disks must be on a class from one of
	// TenantSizedProvisioners, which make volumes of exactly their size.
	TenantStorageRequireSized bool
	TenantSizedProvisioners   []string
	// AppLocalRegistries are registries a self-hosted operator runs beside the
	// platform (APP_LOCAL_REGISTRIES); refused in cloud mode.
	AppLocalRegistries []string
	// AppRegistry is the platform's registry for git-built images (EXC-540).
	AppRegistry AppRegistryConfig
	// SingleHostApps is how apps run when PROVISIONER_MODE=docker (EXC-575).
	SingleHostApps SingleHostAppsConfig
	// AppDiskToolsImage runs the app-disk usage probe and lowering copy.
	AppDiskToolsImage string
	// StorageBudgetPercent is the share of the storage every volume together
	// may take; the storage is the LVM volume group's size, or StorageNodeCapacity.
	StorageBudgetPercent  int
	StorageNodeCapacity   string
	StorageLVMNamespace   string
	StorageLVMVolumeGroup string
	// AppDomainIssuer is the ACME ClusterIssuer every app hostname and custom
	// domain gets its certificate from; empty serves apps over HTTP only and
	// turns custom domains off.
	AppDomainIssuer string
	// AppWildcardTLS: the edge serves every app hostname with one wildcard
	// certificate as its default, so apps request none and are HTTPS at once.
	AppWildcardTLS bool
	// AppDomainResolver is host:port of the resolver custom-domain CNAMEs are
	// read from; empty uses the host's first nameserver.
	AppDomainResolver string
}

// IsCloud returns true when running in cloud deployment mode. Derived from
// DeploymentMode so the rest of the code has a single boolean to branch on.
// Cloud mode:
//   - Uses Postgres for platform store + vault backend (PLATFORM_DB_URL required)
//   - Enables multi-org create/delete + tier enforcement endpoints
//   - Enforces tier limits in the provisioning service
//
// Self-hosted mode (default):
//   - Uses Postgres for platform store + vault backend, auto-init/unseal at boot
//   - Single default org, no tier enforcement, no billing endpoints
func (c AppConfig) IsCloud() bool {
	return c.DeploymentMode == modeCloud
}

// Validate rejects unsupported config combinations at boot (fail-fast).
// Docker mode is single-tenant by design (one customer/team/org, prod or dev);
// cloud mode is the multi-tenant control plane. Running them together would put
// a multi-tenant control plane on a runtime with no cross-tenant isolation, so
// it is refused rather than silently insecure.
func (c AppConfig) Validate() error {
	if err := validateDeploymentMode(c.DeploymentMode); err != nil {
		return err
	}
	if c.ProvisionerMode == "docker" && c.IsCloud() {
		return errDockerCloudUnsupported
	}
	checks := []func() error{
		c.validateAppTmpPercent,
		c.validateNodeFailureTolerationSeconds,
		c.validateSnapshotSpool,
		c.validateTenantStorageClasses,
		c.validateTenantStorage,
		c.validateEdge,
		c.validateFileStorage,
		c.validateFunctionEgress,
		c.validateBehaviour,
		c.validateAppLocalRegistries,
		c.validateAppBuilds,
		c.validateStandby,
		c.validateAppRegistry,
		func() error { return validateRequestMetricsTargets(c.RequestMetricsTargets) },
		func() error { return validateDBEdgeAddresses(c.DBEdgeAddresses) },
		c.DBIsolation.validate,
		c.DBGuardAuto.validate,
		c.DBIPv6.validate,
		c.validateSites,
		c.validateTrust,
		c.validatePlanBudget,
		c.validateFreeLimits,
		c.validateCredits,
		c.validateCreditMeter,
		c.validateSiteGit,
		c.validateScheduler,
		c.validateAppRoute,
	}
	for _, check := range checks {
		if err := check(); err != nil {
			return err
		}
	}
	return nil
}

// validateScheduler refuses a claim lease that can expire while a healthy
// task is still running or being recorded: the sweep would take the row back
// and run it a second time. The floor is the longest one task can take, a
// sweep deadline, an invocation and the write that records it.
func (c AppConfig) validateScheduler() error {
	if !c.SchedulerEnabled {
		return nil
	}
	floor := c.SchedulerProjectTimeout + scheduler.InvokeTimeout + scheduler.OutcomeTimeout
	if c.SchedulerClaimLease <= floor {
		return fmt.Errorf(
			"EXCALIBASE_SCHEDULER_CLAIM_LEASE_MS %v must exceed %v: the project timeout, the invocation timeout and the outcome write",
			c.SchedulerClaimLease, floor)
	}
	return nil
}

func Load() AppConfig {
	cfg := load()
	loadEmailFrom(&cfg)
	cfg.Behaviour, cfg.BehaviourErr = loadBehaviour()
	cfg.StuckRetryAfter = envDuration("EXCALIBASE_STUCK_RETRY_AFTER", stuckRetryAfter(cfg.PauseTimeout))
	cfg.SelfHealAlertAfter = envInt("EXCALIBASE_SELFHEAL_ALERT_AFTER", 5)
	cfg.Trust = loadTrust()
	cfg.Credits = loadCredits()
	cfg.PlanBudget = loadPlanBudget()
	cfg.CreditMeter = loadCreditMeter()
	cfg.FreeLimits = loadFreeLimits()
	loadTenantStorage(&cfg)
	cfg.SingleHostApps = loadSingleHostApps()
	cfg.SitesGitBuildsEnabled = os.Getenv("SITES_GIT_BUILDS_ENABLED") == "true"
	cfg.SiteGit = loadSiteGit()
	cfg.AppLocalRegistries = loadAppLocalRegistries()
	cfg.AppRegistry = loadAppRegistry()
	cfg.AppBuild = loadAppBuilds()
	cfg.Standby = loadStandby()
	return cfg
}

const (
	modeSelfHosted = "selfhosted"
	modeCloud      = "cloud"
	// emptyModeSet stands for DEPLOYMENT_MODE set to an empty string, which must not pass for unset.
	emptyModeSet = "<empty>"
)

// loadDeploymentMode is selfhosted only when the variable is unset. Any value that is set is kept as
// written, so a typo or stray space reaches Validate and stops the boot instead of running as self-hosted.
func loadDeploymentMode() string {
	value, set := os.LookupEnv("DEPLOYMENT_MODE")
	switch {
	case !set:
		return modeSelfHosted
	case value == "":
		return emptyModeSet
	}
	return value
}

func validateDeploymentMode(mode string) error {
	if mode == "" || mode == modeSelfHosted || mode == modeCloud {
		return nil // "" is the zero value of a config nothing loaded
	}
	return fmt.Errorf("DEPLOYMENT_MODE %q is not %q or %q: a mode nothing recognises must not run as self-hosted, which serves /api/admin on every host", mode, modeSelfHosted, modeCloud)
}

func load() AppConfig {
	deploymentMode := loadDeploymentMode()
	return AppConfig{
		AutoPauseEnabled:         envBool("EXCALIBASE_AUTOPAUSE_ENABLED", deploymentMode == "cloud"),
		AutoPauseInterval:        envDuration("EXCALIBASE_AUTOPAUSE_INTERVAL", defaultAutoPauseInterval),
		Port:                     envOr("PORT", "24005"),
		StoragePath:              envOr("STORAGE_PATH", "../provisioning-data"),
		LogLevel:                 envOr("LOG_LEVEL", "debug"),
		PlatformDBURL:            platformDBURL(),
		MigrationsAtBoot:         envBool("MIGRATIONS_AT_BOOT", true),
		NatsURL:                  envOr("NATS_URL", ""),
		NatsUser:                 envOr("NATS_USER", natsauth.PrincipalProvisioning),
		NatsPassword:             os.Getenv("NATS_PASSWORD"),
		NatsCDCStream:            envOr("NATS_CDC_STREAM", "CDC"),
		RegistrationMode:         envOr("REGISTRATION_MODE", "open"),
		PublicPort:               os.Getenv("PUBLIC_PORT"),
		TrustedProxyCIDRs:        envTrustedProxyCIDRs("TRUSTED_PROXY_CIDRS"),
		DBEndpointDomain:         envDBEndpointDomain("EXCALIBASE_DB_ENDPOINT_DOMAIN"),
		DBEndpointPorts:          envDBEndpointPortRange("EXCALIBASE_DB_ENDPOINT_PORT_RANGE"),
		DBEndpointPortQuarantine: envDuration("EXCALIBASE_DB_ENDPOINT_PORT_QUARANTINE", DefaultDBEndpointPortQuarantine),
		DBEndpointSharedIPKey:    envOr("EXCALIBASE_DB_ENDPOINT_SHARED_IP_KEY", DefaultDBEndpointSharedIPKey),
		DBEdgeDatapath:           envDBEdgeDatapath(EnvDBEdgeDatapath),

		JWTRequireAud:                  envBool("JWT_REQUIRE_AUD", true),
		JWTAudPrefix:                   envOr("AUTH_AUD_PREFIX", "excalibase:"),
		BootstrapServicePermissions:    ParseBootstrapServicePermissions(os.Getenv("BOOTSTRAP_SERVICE_PERMISSIONS")),
		CORSOrigins:                    parseCORSOrigins(envOr("CORS_ORIGINS", "https://app.excalibase.io")),
		WatcherChartPath:               envOr("WATCHER_CHART_PATH", "/charts/excalibase-watcher"),
		WatcherImage:                   os.Getenv("WATCHER_IMAGE"),
		DocumentDBWatcherImage:         os.Getenv("DOCUMENTDB_WATCHER_IMAGE"),
		WatcherNatsURL:                 os.Getenv("WATCHER_NATS_URL"),
		DockerCDCNetwork:               os.Getenv("DOCKER_CDC_NETWORK"),
		DenoRuntimeURL:                 envOr("DENO_RUNTIME_URL", "http://deno-runtime.serverless.svc.cluster.local:8000"),
		DenoRuntimeURLEnv:              os.Getenv("DENO_RUNTIME_URL"),
		DenoRuntimeSecret:              envOr("DENO_RUNTIME_SECRET", ""),
		DenoNamespace:                  envOr("DENO_NAMESPACE", "serverless"),
		DenoRuntimeImage:               os.Getenv("DENO_RUNTIME_IMAGE"),
		DenoProvisioningURL:            os.Getenv("DENO_PROVISIONING_URL"),
		FunctionCallerContainer:        envOr("FUNCTION_CALLER_CONTAINER", "excalibase-provisioning"),
		VaultURL:                       envOr("VAULT_URL", ""),
		VaultPAT:                       envOr("VAULT_PAT", ""),
		DeploymentMode:                 deploymentMode,
		PublicBaseURL:                  envOr("PUBLIC_BASE_URL", "https://api.excalibase.io"),
		MCPDataPlaneURL:                mcpDataPlaneURL(),
		AdminHost:                      strings.ToLower(strings.TrimSpace(os.Getenv("ADMIN_HOST"))),
		TriageOwnerRefKey:              strings.TrimSpace(os.Getenv("TRIAGE_OWNER_REF_KEY")),
		AdminAccessTeamDomain:          strings.ToLower(strings.TrimSpace(os.Getenv("ADMIN_ACCESS_TEAM_DOMAIN"))),
		AdminAccessAud:                 strings.TrimSpace(os.Getenv("ADMIN_ACCESS_AUD")),
		AdminGitHub:                    loadAdminGitHub(),
		InsecureCookies:                os.Getenv("STUDIO_INSECURE_COOKIES") == "true",
		StudioURL:                      strings.TrimRight(strings.TrimSpace(os.Getenv("STUDIO_URL")), "/"),
		SigningKeyAccessTTL:            time.Duration(max(60, envInt("SIGNING_KEY_ACCESS_TTL_SECONDS", 3600))) * time.Second,
		AuthInternalURL:                strings.TrimRight(strings.TrimSpace(os.Getenv("AUTH_INTERNAL_URL")), "/"),
		KubeconfigPath:                 envOr("KUBECONFIG_PATH", ""),
		KubeAPIURL:                     envOr("KUBE_API_URL", ""),
		KubeBearerToken:                envOr("KUBE_BEARER_TOKEN", ""),
		KubeCACert:                     envOr("KUBE_CA_CERT", ""),
		KubeInsecureSkipVerify:         envOr("KUBE_INSECURE_SKIP_VERIFY", "") == "true",
		ProjectNamespaceRole:           os.Getenv("PROJECT_NAMESPACE_ROLE"),
		ProvisioningServiceAccount:     os.Getenv("PROVISIONING_SERVICE_ACCOUNT"),
		PodNamespace:                   os.Getenv("POD_NAMESPACE"),
		SupportEmail:                   envOr("SUPPORT_EMAIL", "support@excalibase.io"),
		AcceptableUseURL:               envOr("ACCEPTABLE_USE_URL", "https://excalibase.io/acceptable-use"),
		EmailProductName:               envOr("EMAIL_PRODUCT_NAME", "Excalibase"),
		EmailReplyTo:                   envOr("EMAIL_REPLY_TO", ""),
		StoragePublicURL:               envOr("STORAGE_PUBLIC_URL", ""),
		S3PublicURL:                    envOr("S3_PUBLIC_URL", ""),
		LokiURL:                        envOr("LOKI_URL", ""),
		LogForwarderToken:              os.Getenv("LOG_FORWARDER_TOKEN"),
		RequestMetricsTargets:          loadRequestMetricsTargets(),
		DBEdgeAddresses:                loadDBEdgeAddresses(),
		DBIsolation:                    loadDBIsolation(),
		DBGuardAuto:                    loadDBGuardAuto(),
		DBIPv6:                         loadDBIPv6(),
		HostMetrics:                    loadHostMetrics(),
		NetMeter:                       loadNetMeter(),
		HostLogs:                       loadHostLogs(),
		PromURL:                        envOr("PROM_URL", ""),
		FnEgressDefaultHosts:           envOr("EXCALIBASE_FN_EGRESS_DEFAULT_HOSTS", ""),
		CapacityHeadroomPercent:        envInt("CAPACITY_HEADROOM_PERCENT", 15),
		ServerlessIdleMinutes:          envInt("SERVERLESS_IDLE_MINUTES", 30),
		ProvisionerMode:                envOr("PROVISIONER_MODE", "k8s"),
		DockerDBPublic:                 envOr("DOCKER_DB_PUBLIC", "") == "true",
		DockerNetwork:                  envOr("DOCKER_NETWORK", ""),
		DockerHost:                     envOr("DOCKER_HOST", ""),
		DockerCertPath:                 envOr("DOCKER_CERT_PATH", ""),
		DockerTLSVerify:                envOr("DOCKER_TLS_VERIFY", "") != "",
		HostFirewallContainer:          hostFirewallContainerOf(envOr("ENGINE_SOCKET_UID", ""), envOr("HOST_FIREWALL_CONTAINER", "")),
		RestoreReadyTimeout:            envDuration("EXCALIBASE_RESTORE_READY_TIMEOUT", defaultRestoreReadyTimeout),
		PauseTimeout:                   envDuration("EXCALIBASE_PAUSE_TIMEOUT", defaultPauseTimeout),
		WALArchiveAlertAfter:           envDuration("EXCALIBASE_WAL_ARCHIVE_ALERT_AFTER", defaultWALArchiveAlertAfter),
		RoleCertAlertAfter:             envDuration("EXCALIBASE_ROLE_CERT_ALERT_AFTER", defaultWALArchiveAlertAfter),
		BackupRecordSyncInterval:       envDuration("EXCALIBASE_BACKUP_RECORD_SYNC_INTERVAL", defaultBackupRecordSyncInterval),
		BackupRecordSyncLookback:       envDuration("EXCALIBASE_BACKUP_RECORD_SYNC_LOOKBACK", defaultBackupRecordSyncLookback),
		DeployWait:                     envDuration("EXCALIBASE_DEPLOY_WAIT", defaultDeployWait),
		ShutdownTimeout:                envDuration("SHUTDOWN_TIMEOUT", defaultShutdownTimeout),
		ShutdownDrainDelay:             envDuration("SHUTDOWN_DRAIN_DELAY", defaultDrainDelay(envOr("PROVISIONER_MODE", "k8s"))),
		PlatformDBMaxConns:             envPlatformDBMaxConns(),
		ProvisioningReplicas:           envPositiveInt("PROVISIONING_REPLICAS", 1),
		SchedulerEnabled:               envBool("EXCALIBASE_SCHEDULER_ENABLED", true),
		DueWorkEnabled:                 envBool("EXCALIBASE_DUE_WORK_ENABLED", false),
		SchedulerPollInterval:          envMillis("EXCALIBASE_SCHEDULER_POLL_MS", defaultSchedulerPoll),
		SchedulerCronInterval:          envMillis("EXCALIBASE_CRON_POLL_MS", defaultSchedulerCronPoll),
		AutoMigrate:                    envBool("EXCALIBASE_AUTO_MIGRATE", true),
		SchedulerBatch:                 envPositiveInt("EXCALIBASE_SCHEDULER_BATCH", 32),
		SchedulerProjectConcurrency:    envPositiveInt("EXCALIBASE_SCHEDULER_PROJECT_CONCURRENCY", 4),
		SchedulerGlobalConcurrency:     envPositiveInt("EXCALIBASE_SCHEDULER_CONCURRENCY", 32),
		SchedulerMaxArgsBytes:          envPositiveInt("EXCALIBASE_SCHEDULER_MAX_ARGS_BYTES", 1024*1024),
		SchedulerMaxAttempts:           envPositiveInt("EXCALIBASE_SCHEDULER_MAX_ATTEMPTS", 5),
		CronMinInterval:                envMillis("EXCALIBASE_CRON_MIN_INTERVAL_MS", time.Minute),
		CronMaxJobsPerProject:          envPositiveInt("EXCALIBASE_CRON_MAX_JOBS", 100),
		SchedulerProjectTimeout:        envMillis("EXCALIBASE_SCHEDULER_PROJECT_TIMEOUT_MS", defaultSchedulerProjectTimeout),
		SchedulerClaimLease:            envMillis("EXCALIBASE_SCHEDULER_CLAIM_LEASE_MS", defaultSchedulerClaimLease),
		ProjectDBMaxOpenConns:          envPositiveInt("EXCALIBASE_PROJECT_DB_MAX_CONNS", 2),
		ProjectDBMaxPools:              envPositiveInt("EXCALIBASE_PROJECT_DB_MAX_POOLS", 64),
		ProjectDBStatementTimeout:      envMillis("EXCALIBASE_PROJECT_DB_STATEMENT_TIMEOUT_MS", defaultProjectDBStatementTimeout),
		ProjectDBLockTimeout:           envMillis("EXCALIBASE_PROJECT_DB_LOCK_TIMEOUT_MS", defaultProjectDBLockTimeout),
		SQLLockTimeout:                 envMillis("EXCALIBASE_SQL_LOCK_TIMEOUT_MS", defaultSQLLockTimeout),
		SQLLockRetries:                 max(0, envInt("EXCALIBASE_SQL_LOCK_RETRIES", defaultSQLLockRetries)),
		EmailProvider:                  strings.ToLower(strings.TrimSpace(os.Getenv("EMAIL_PROVIDER"))),
		SESAccessKeyID:                 os.Getenv("SES_ACCESS_KEY_ID"),
		SESSecretAccessKey:             os.Getenv("SES_SECRET_ACCESS_KEY"),
		SESRegion:                      envOr("SES_REGION", "us-east-1"),
		SESConfigurationSet:            os.Getenv("SES_CONFIGURATION_SET"),
		ResendAPIKey:                   os.Getenv("RESEND_API_KEY"),
		SMTPHost:                       strings.TrimSpace(os.Getenv("SMTP_HOST")),
		SMTPPort:                       envInt("SMTP_PORT", 0),
		SMTPTLS:                        strings.ToLower(strings.TrimSpace(os.Getenv("SMTP_TLS"))),
		SMTPUsername:                   os.Getenv("SMTP_USERNAME"),
		SMTPPassword:                   os.Getenv("SMTP_PASSWORD"),
		SMTPCAFile:                     os.Getenv("SMTP_CA_FILE"),
		R2AccessKeyID:                  os.Getenv("R2_ACCESS_KEY_ID"),
		R2SecretAccessKey:              os.Getenv("R2_SECRET_ACCESS_KEY"),
		R2Endpoint:                     os.Getenv("R2_ENDPOINT"),
		R2Bucket:                       os.Getenv("R2_BUCKET"),
		R2Region:                       os.Getenv("R2_REGION"),
		FileStorage:                    loadFileStorage(),
		BackupAccessKeyID:              envOr("BACKUP_DEFAULT_ACCESS_KEY_ID", os.Getenv("R2_ACCESS_KEY_ID")),
		BackupSecretAccessKey:          envOr("BACKUP_DEFAULT_SECRET_ACCESS_KEY", os.Getenv("R2_SECRET_ACCESS_KEY")),
		BackupEndpoint:                 envOr("BACKUP_DEFAULT_ENDPOINT", os.Getenv("R2_ENDPOINT")),
		BackupBucket:                   envOr("BACKUP_DEFAULT_BUCKET", "excalibase-backups"),
		BackupCredentialsProvider:      os.Getenv("BACKUP_CREDENTIALS_PROVIDER"),
		BackupCredentialsTTL:           envDuration("BACKUP_CREDENTIALS_TTL", defaultBackupCredentialsTTL),
		BackupCredentialsRenewInterval: envDuration("BACKUP_CREDENTIALS_RENEW_INTERVAL", defaultBackupCredentialsRenewInterval),
		BackupRegion:                   envOr("BACKUP_DEFAULT_REGION", "auto"),
		FnReplayEnabled:                envBool("EXCALIBASE_FN_REPLAY_ENABLED", true),
		LoginAccountFailureCap:         envLoginAccountFailureCap("LOGIN_ACCOUNT_FAILURE_CAP"),
		FnReplayPollInterval:           envMillis("EXCALIBASE_FN_REPLAY_POLL_MS", defaultReplayPoll),
		AppHostingEnabled:              envOr("APP_HOSTING_ENABLED", "") == "true",
		SitesEnabled:                   os.Getenv("SITES_ENABLED") == "true",
		Sites:                          loadSites(),
		DarkFeatures:                   loadDarkFeatures(),
		SignupsPerHour:                 envInt("SIGNUPS_PER_NETWORK_PER_HOUR", 10),
		CrashLoop:                      loadCrashLoop(),
		LogRetention:                   loadLogRetention(),
		DocumentDBEnabled:              envOr("DOCUMENTDB_ENABLED", "") == "true",
		MySQLEnabled:                   os.Getenv("MYSQL_ENABLED") == "true",
		AppRuntimeClass:                envOr("APP_RUNTIME_CLASS", "gvisor"),
		AppEgressExtraDenyCIDRs:        envEgressExtraDenyCIDRs("APP_EGRESS_EXTRA_DENY_CIDRS"),
		AppTmpPercent:                  envTmpPercent("APP_TMP_PERCENT"),
		NodeFailureTolerationSeconds:   envNodeFailureTolerationSeconds("NODE_FAILURE_TOLERATION_SECONDS"),
		SnapshotSpoolPath:              snapshotSpoolPath(envOr("STORAGE_PATH", "../provisioning-data")),
		SnapshotSpoolMaxBytes:          snapshotSpoolMaxBytes(),
		BuildEgressExtraDenyCIDRs:      envEgressExtraDenyCIDRs("BUILD_EGRESS_EXTRA_DENY_CIDRS"),
		AppDomain:                      os.Getenv("APP_DOMAIN"),
		AppIngressClass:                envOr("APP_INGRESS_CLASS", "haproxy"),
		AppIngressFromNamespace:        os.Getenv("APP_INGRESS_FROM_NAMESPACE"),
		AppIngressFromLabels:           envIngressFromLabels("APP_INGRESS_FROM_LABELS"),
		EdgeNamespace:                  os.Getenv("EDGE_NAMESPACE"),
		EdgePodLabels:                  envIngressFromLabels("EDGE_POD_LABELS"),
		EdgeNodes:                      envEdgeNodes(),
		EdgePodPorts:                   envEdgePodPorts("EDGE_POD_PORTS"),
		FunctionEgressPolicy:           envOr("FUNCTION_EGRESS_POLICY", FunctionEgressNetworkPolicy),
		TenantStorageClass:             strings.TrimSpace(os.Getenv("TENANT_STORAGE_CLASS")),
		TenantStorageClasses:           envList("TENANT_STORAGE_CLASSES"),
		AppDiskStorageClass:            strings.TrimSpace(os.Getenv("APP_DISK_STORAGE_CLASS")),
		AppDiskGVisorVerified:          os.Getenv("APP_DISK_NOEXEC_GVISOR_VERIFIED") == "true",
		AppDomainIssuer:                os.Getenv("APP_DOMAIN_ISSUER"),
		AppWildcardTLS:                 envOr("APP_WILDCARD_TLS", "") == "true",
		AppDomainResolver:              os.Getenv("APP_DOMAIN_RESOLVER"),
	}
}

// defaultReplayPoll matches edgefn.DefaultReplayInterval; kept here so the
// operator-facing default lives with the rest of the configuration.
const defaultReplayPoll = 15 * time.Second

// Scheduler cadences. 5s is a compromise between task latency and the load
// a sweep puts on every tenant database; 60s is the finest granularity a
// 5-field cron expression can express anyway.
const (
	defaultSchedulerPoll     = 5 * time.Second
	defaultSchedulerCronPoll = 60 * time.Second
)

// Bounds on a tenant database that will not answer. 30s is long enough for a
// batch of claims on a healthy project and short enough that a hostile one
// costs the sweep a single tick; a lock not granted in 5s is one being held.
const (
	defaultSchedulerProjectTimeout   = 30 * time.Second
	defaultProjectDBStatementTimeout = 30 * time.Second
	defaultProjectDBLockTimeout      = 5 * time.Second
	defaultSQLLockTimeout            = 5 * time.Second
	defaultSQLLockRetries            = 3
	// Comfortably past the 40s invocation timeout, so a lease only expires
	// on a replica that died or a runtime that never answered.
	defaultSchedulerClaimLease = 5 * time.Minute
)

// parseMillis reads an interval given in milliseconds. An empty value means
// "not set"; anything present but unusable is an error rather than a
// silently substituted default.
func parseMillis(raw string, fallback time.Duration) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback, nil
	}
	ms, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("%q is not a whole number of milliseconds", raw)
	}
	if ms <= 0 {
		return 0, fmt.Errorf("%q must be positive", raw)
	}
	return time.Duration(ms) * time.Millisecond, nil
}

func envMillis(key string, fallback time.Duration) time.Duration {
	d, err := parseMillis(os.Getenv(key), fallback)
	if err != nil {
		log.Fatalf("%s: %v", key, err)
	}
	return d
}

// Flag is one operator switch: the environment variable that sets it, the
// AppConfig field it lands on, and its effective value. The boot-time
// wiring check walks these so an enabled feature with a missing dependency
// cannot start.
type Flag struct {
	Env     string
	Field   string
	Enabled bool
}

// FeatureFlags declares every boolean switch on AppConfig. Adding a boolean
// to AppConfig without adding it here fails the config package's own test,
// which is what keeps the wiring check exhaustive.
func (c AppConfig) FeatureFlags() []Flag {
	return []Flag{
		{Env: "EXCALIBASE_SCHEDULER_ENABLED", Field: "SchedulerEnabled", Enabled: c.SchedulerEnabled},
		{Env: "EXCALIBASE_DUE_WORK_ENABLED", Field: "DueWorkEnabled", Enabled: c.DueWorkEnabled},
		{Env: "EXCALIBASE_AUTO_MIGRATE", Field: "AutoMigrate", Enabled: c.AutoMigrate},
		{Env: "MIGRATIONS_AT_BOOT", Field: "MigrationsAtBoot", Enabled: c.MigrationsAtBoot},
		{Env: "EXCALIBASE_AUTOPAUSE_ENABLED", Field: "AutoPauseEnabled", Enabled: c.AutoPauseEnabled},
		{Env: "EXCALIBASE_FN_REPLAY_ENABLED", Field: "FnReplayEnabled", Enabled: c.FnReplayEnabled},
		{Env: "JWT_REQUIRE_AUD", Field: "JWTRequireAud", Enabled: c.JWTRequireAud},
		{Env: "KUBE_INSECURE_SKIP_VERIFY", Field: "KubeInsecureSkipVerify", Enabled: c.KubeInsecureSkipVerify},
		{Env: "DOCKER_DB_PUBLIC", Field: "DockerDBPublic", Enabled: c.DockerDBPublic},
		{Env: "DOCKER_TLS_VERIFY", Field: "DockerTLSVerify", Enabled: c.DockerTLSVerify},
		{Env: "APP_HOSTING_ENABLED", Field: "AppHostingEnabled", Enabled: c.AppHostingEnabled},
		{Env: "APP_DISK_NOEXEC_GVISOR_VERIFIED", Field: "AppDiskGVisorVerified", Enabled: c.AppDiskGVisorVerified},
		{Env: "SITES_ENABLED", Field: "SitesEnabled", Enabled: c.SitesEnabled},
		{Env: "STUDIO_INSECURE_COOKIES", Field: "InsecureCookies", Enabled: c.InsecureCookies},
		{Env: "SITES_GIT_BUILDS_ENABLED", Field: "SitesGitBuildsEnabled", Enabled: c.SitesGitBuildsEnabled},
		{Env: "APP_WILDCARD_TLS", Field: "AppWildcardTLS", Enabled: c.AppWildcardTLS},
		{Env: "DOCUMENTDB_ENABLED", Field: "DocumentDBEnabled", Enabled: c.DocumentDBEnabled},
		{Env: "MYSQL_ENABLED", Field: "MySQLEnabled", Enabled: c.MySQLEnabled},
		{Env: "TENANT_STORAGE_REQUIRE_SIZED", Field: "TenantStorageRequireSized", Enabled: c.TenantStorageRequireSized},
	}
}

// MySQLInstalled is whether MySQL clusters may exist and count against the
// storage budget: the MOCO operator is installed.
func (c AppConfig) MySQLInstalled() bool {
	return c.MySQLEnabled
}

// CheckStudioURL refuses a missing or malformed STUDIO_URL. Emailed links are
// built from it and never from a request, so the server must not start
// without a real origin.
func (c AppConfig) CheckStudioURL() error {
	if c.StudioURL == "" {
		return errors.New("STUDIO_URL must be set to the Studio origin, e.g. https://studio.example.com")
	}
	parsed, err := url.Parse(c.StudioURL)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		return fmt.Errorf("STUDIO_URL %q is not an http(s) origin", c.StudioURL)
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") {
		return fmt.Errorf("STUDIO_URL %q must be an origin without a path or query", c.StudioURL)
	}
	return nil
}

// CheckPublicListener refuses to start without the edge's own listener and
// the edge addresses it believes.
func (c AppConfig) CheckPublicListener() error {
	if c.PublicPort == "" {
		return errors.New("PUBLIC_PORT must be set: the port only the edge reaches")
	}
	if n, err := strconv.Atoi(c.PublicPort); err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("PUBLIC_PORT %q is not a port", c.PublicPort)
	}
	if c.PublicPort == c.Port {
		return errors.New("PUBLIC_PORT must differ from PORT: in-cluster callers must not reach the edge's listener")
	}
	if len(c.TrustedProxyCIDRs) == 0 {
		return errors.New("TRUSTED_PROXY_CIDRS must name the edge: the public listener believes X-Forwarded-For only from it")
	}
	return nil
}

// CheckAdminHost refuses an admin-console fence that cannot work, and a cloud
// install whose host is not behind Access. A cloud install with no ADMIN_HOST
// boots with the console off (AdminConsoleDisabled). It refuses: a host that
// is not a bare hostname, Access settings without a host to fence, or half of
// the Access pair, which would silently leave the console behind the host
// header alone.
func (c AppConfig) CheckAdminHost() error {
	for name, value := range map[string]string{"ADMIN_HOST": c.AdminHost, "ADMIN_ACCESS_TEAM_DOMAIN": c.AdminAccessTeamDomain} {
		if strings.ContainsAny(value, "/@ ") || strings.Contains(value, "://") {
			return fmt.Errorf("%s %q must be a bare hostname such as admin.example.com", name, value)
		}
	}
	// A cloud install with a host must put it behind Access: a host alone is
	// only a header an attacker can send straight to the origin.
	if c.IsCloud() && c.AdminHost != "" && (c.AdminAccessTeamDomain == "" || c.AdminAccessAud == "") {
		return errors.New("ADMIN_HOST on a cloud install needs ADMIN_ACCESS_TEAM_DOMAIN and ADMIN_ACCESS_AUD: the admin console must sit behind Cloudflare Access")
	}
	if (c.AdminAccessTeamDomain == "") != (c.AdminAccessAud == "") {
		return errors.New("ADMIN_ACCESS_TEAM_DOMAIN and ADMIN_ACCESS_AUD must be set together")
	}
	if c.AdminAccessTeamDomain != "" && c.AdminHost == "" {
		return errors.New("ADMIN_ACCESS_TEAM_DOMAIN needs ADMIN_HOST: there is no admin host to put behind Access")
	}
	return c.AdminGitHub.check(c.AdminHost)
}

// AdminConsoleDisabled is whether the operator console is off: a cloud install
// with no ADMIN_HOST serves no /api/admin route at all, on any host, except the
// service-account routes. Self-hosted keeps serving it.
func (c AppConfig) AdminConsoleDisabled() bool {
	return c.IsCloud() && c.AdminHost == ""
}

// AdminOrigin is the page origin of the admin console, derived from ADMIN_HOST,
// or "" when none is set. The Studio session cookie is trusted from it.
func (c AppConfig) AdminOrigin() string {
	if c.AdminHost == "" {
		return ""
	}
	return "https://" + c.AdminHost
}

// AdminAccessEnabled is whether the admin host demands a Cloudflare Access assertion.
func (c AppConfig) AdminAccessEnabled() bool {
	return c.AdminHost != "" && c.AdminAccessTeamDomain != "" && c.AdminAccessAud != ""
}

// CheckDenoRuntimeImage refuses a k8s install whose per-project function
// runtime image is missing or floating (EXC-447): customer code runs in it, so
// a push to a moving tag must not change what runs. A value set on any mode is
// checked too; there is no default.
//
// A runtime image from EXC-965 on ignores RUNTIME_SECRET unless it is told to read it: k8s pods get
// RUNTIME_SECRET_FROM_ENV=1 from this server (runtimeSecretFromEnvName), single-host containers get
// RUNTIME_SECRET_FILE and a read-only secret volume. An older server that does not send either breaks
// every runtime on the new image, so the image and the server that makes the pods move together.
func (c AppConfig) CheckDenoRuntimeImage() error {
	runsPods := c.ProvisionerMode != "docker" && c.DenoRuntimeSecret != ""
	if c.DenoRuntimeImage == "" && !runsPods {
		return nil
	}
	if c.DenoRuntimeImage == "" {
		return errors.New("DENO_RUNTIME_IMAGE must be set to a release version or a digest: project function runtimes have no default image")
	}
	if err := imageref.RequirePinned(c.DenoRuntimeImage); err != nil {
		return fmt.Errorf("DENO_RUNTIME_IMAGE: %w", err)
	}
	return nil
}

// CheckDenoProvisioningURL refuses a k8s install that runs functions without
// naming where its per-project runtimes reach provisioning: ctx.storage would
// fail in every project, and no address is guessed in its place.
func (c AppConfig) CheckDenoProvisioningURL() error {
	if c.ProvisionerMode == "docker" || c.DenoRuntimeSecret == "" {
		return nil
	}
	if c.DenoProvisioningURL == "" {
		return errors.New("DENO_PROVISIONING_URL must be set: project function runtimes call provisioning at this address")
	}
	parsed, err := url.Parse(c.DenoProvisioningURL)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		return fmt.Errorf("DENO_PROVISIONING_URL %q is not an http(s) address", c.DenoProvisioningURL)
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") {
		return fmt.Errorf("DENO_PROVISIONING_URL %q must be an address without a path or query", c.DenoProvisioningURL)
	}
	return nil
}

func parseCORSOrigins(raw string) []string {
	if raw == "" {
		log.Fatal("CORS_ORIGINS must be set; refusing to start with no origin allowlist")
	}
	if raw == "*" {
		return []string{"*"}
	}
	parts := strings.Split(raw, ",")
	origins := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			origins = append(origins, p)
		}
	}
	if len(origins) == 0 {
		log.Fatal("CORS_ORIGINS contained only empty values; refusing to start")
	}
	return origins
}

// A project's backup credential lives 12 hours and is renewed at half-life,
// so the renewer can be down for 6 hours before WAL archiving is at risk,
// while a copied credential stops working within 12 hours. Renewal is
// checked every 10 minutes.
const (
	defaultBackupCredentialsTTL           = 12 * time.Hour
	defaultBackupCredentialsRenewInterval = 10 * time.Minute
)

// defaultRestoreReadyTimeout bounds the wait for a recovered database to be
// observed ready. Restores replay WAL, so the budget is generous.
const defaultRestoreReadyTimeout = 15 * time.Minute

// A backup finishes within minutes, so a ten-minute pass sees it turn final,
// and a three-day lookback survives a long outage of the leading replica.
const (
	defaultBackupRecordSyncInterval = 10 * time.Minute
	defaultBackupRecordSyncLookback = 72 * time.Hour
)

// defaultWALArchiveAlertAfter is long enough that a restart or a brief store
// outage clears first, and short next to the hours a credential or a disk lasts.
const defaultWALArchiveAlertAfter = 30 * time.Minute

// defaultPauseTimeout bounds each observed wait inside a pause. Stopping a
// busy database takes minutes: the pre-pause backup has to finish and
// postgres has to shut down cleanly.
const defaultPauseTimeout = 10 * time.Minute

// defaultDeployWait outlasts the app rollout timeout (10 minutes), so a
// waited deploy normally finishes inside it.
const defaultDeployWait = 11 * time.Minute

// defaultShutdownTimeout lets ordinary requests finish; a deploy wait that
// runs longer is cut and its caller polls again.
const defaultShutdownTimeout = 30 * time.Second

// defaultDrainDelay is the pause between failing readiness and closing the
// listeners: long enough for kube-proxy and the edge to drop the endpoint.
func defaultDrainDelay(provisionerMode string) time.Duration {
	if provisionerMode == "docker" {
		return 0
	}
	return 5 * time.Second
}

// defaultAutoPauseInterval is the idle sweep's period (EXC-280).
const defaultAutoPauseInterval = time.Hour

// stuckRetryAfter outlasts a pause's two waits without a row write, for the
// pre-pause backup and then the workload stop, each bounded by pauseTimeout.
func stuckRetryAfter(pauseTimeout time.Duration) time.Duration {
	return 2 * pauseTimeout
}

// DefaultPlatformDBMaxConns is the platform database pool size. It leaves
// room for roughly a dozen concurrent lifecycle operations alongside ordinary
// query traffic.
const DefaultPlatformDBMaxConns = 20

// MinPlatformDBMaxConns is the smallest pool that can do any work at all:
// every standing leadership claim (backup scheduler, idle pause, storage
// reap and the other sweepers) shares one pinned session, plus one for a
// query. Project lifecycle locks use a pool of their own (LifecycleLock). Tenant databases are reached through their own pools and cost
// nothing here.
const MinPlatformDBMaxConns = 7

// parsePlatformDBMaxConns reads the pool size, treating an empty value as
// "not set". A value that is present but unusable is an error rather than a
// silent fallback: an operator who set it deliberately must not be left with
// a pool they did not choose and no way to notice.
func parsePlatformDBMaxConns(raw string) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return DefaultPlatformDBMaxConns, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("%q is not a number", raw)
	}
	if n < MinPlatformDBMaxConns {
		return 0, fmt.Errorf(
			"%d is below the minimum of %d: the control plane's standing leadership claims share one connection, and it needs more for queries",
			n, MinPlatformDBMaxConns)
	}
	return n, nil
}

// envPlatformDBMaxConns refuses to start on a pool that cannot work.
func envPlatformDBMaxConns() int {
	n, err := parsePlatformDBMaxConns(os.Getenv("PLATFORM_DB_MAX_CONNS"))
	if err != nil {
		log.Fatalf("PLATFORM_DB_MAX_CONNS: %v", err)
	}
	return n
}

// parseDuration reads a Go duration, treating an empty value as "not set".
// A value that is present but unreadable is an error: silently falling back
// would run the platform on a budget the operator did not choose.
func parseDuration(raw string, fallback time.Duration) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("%q is not a duration (e.g. 15m, 90s)", raw)
	}
	if d <= 0 {
		return 0, fmt.Errorf("%q must be positive", raw)
	}
	return d, nil
}

// envDuration refuses to start on a misconfigured duration rather than
// silently substituting the default.
func envDuration(key string, fallback time.Duration) time.Duration {
	d, err := parseDuration(os.Getenv(key), fallback)
	if err != nil {
		log.Fatalf("%s: %v", key, err)
	}
	return d
}

// mcpDataPlaneURL is an address an operator set: MCP_DATA_PLANE_URL, else an
// explicit PUBLIC_BASE_URL, never PublicBaseURL's built-in default.
func mcpDataPlaneURL() string {
	for _, key := range []string{"MCP_DATA_PLANE_URL", "PUBLIC_BASE_URL"} {
		if value := strings.TrimRight(strings.TrimSpace(os.Getenv(key)), "/"); value != "" {
			return value
		}
	}
	return ""
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// envBool reads a boolean flag. Accepts 1/true/yes/on and 0/false/no/off
// (case-insensitive); unset or unrecognised values yield the fallback.
func envBool(key string, fallback bool) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	return fallback
}

// parsePositiveInt reads a whole number that must be positive. Present but
// unusable is an error: a limit the operator did not choose is not a limit.
func parsePositiveInt(raw string, fallback int) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("%q is not a whole number", raw)
	}
	if n <= 0 {
		return 0, fmt.Errorf("%q must be positive", raw)
	}
	return n, nil
}

func envPositiveInt(key string, fallback int) int {
	n, err := parsePositiveInt(os.Getenv(key), fallback)
	if err != nil {
		log.Fatalf("%s: %v", key, err)
	}
	return n
}

// minLoginAccountFailureCap sits above the 20 attempts an account takes before
// sign-in starts to wait, so the cap is always a real backstop.
const minLoginAccountFailureCap = 100

func envLoginAccountFailureCap(key string) int {
	limit, err := parseLoginAccountFailureCap(os.Getenv(key))
	if err != nil {
		log.Fatalf("%s: %v", key, err)
	}
	return limit
}

func parseLoginAccountFailureCap(raw string) (int, error) {
	if strings.TrimSpace(raw) == "" {
		return 1000, nil
	}
	limit, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || limit < minLoginAccountFailureCap {
		return 0, fmt.Errorf("%q is not a whole number of at least %d", raw, minLoginAccountFailureCap)
	}
	return limit, nil
}

func envInt(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

// envTrustedProxyCIDRs fails fast on a malformed list: silently trusting
// nobody would collapse every client behind the edge into one limiter bucket.
func envTrustedProxyCIDRs(key string) []*net.IPNet {
	nets, err := clientaddr.ParseTrustedProxies(os.Getenv(key))
	if err != nil {
		log.Fatalf("%s: %v", key, err)
	}
	return nets
}

// hostFirewallContainerOf is the firewall this host's tenants wait for. On rootless Podman (engine socket uid 0)
// the proxy holds no tenant back, and its healthchecks may never run, so there is none.
func hostFirewallContainerOf(engineSocketUID, container string) string {
	if engineSocketUID == "0" {
		return ""
	}
	return container
}
