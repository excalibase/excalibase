// Package features decides whether a feature that ships dark is on (EXC-554).
// Feature code asks Flags with the request's context and never reads the
// environment, so per-org overrides or a flag service can replace Static
// later without touching it.
package features

import (
	"context"
	"net/http"
)

type Feature string

const (
	// MCP is the hosted MCP endpoint for coding tools and its Studio pages (EXC-544).
	MCP Feature = "mcp"
	// Pipeline is CI deploy by image, deploy status polling and auto-deploy (EXC-542/543/545).
	Pipeline Feature = "pipeline"
	// AppStorage is the app-user storage API at /storage/v1/{projectId} and its bucket access rules (EXC-560).
	AppStorage Feature = "appstorage"
	// MySQL is creating MySQL projects on MOCO and their Studio card (ADR 0041, EXC-583).
	MySQL Feature = "mysql"
	// MySQLPITR ships MySQL binlogs between backups, so a point-in-time
	// restore reaches about a minute ago instead of the last backup (EXC-587).
	MySQLPITR Feature = "mysqlpitr"
	// SlowQueries is the slow-queries page and tool, and pg_stat_statements
	// on the clusters it creates (EXC-654).
	SlowQueries Feature = "slowqueries"
	// Backfill runs a customer's UPDATE over a table in key-range batches with
	// progress, stop and resume: a bulk write to their data (EXC-935).
	Backfill Feature = "backfill"
	// RequestMetrics is the request charts: graphql and auth scraped into
	// per-project request, error and latency history (EXC-656).
	RequestMetrics Feature = "requestmetrics"
	// Advisors are a project's security and performance checks, in Studio and MCP (EXC-655).
	Advisors Feature = "advisors"
	// MetricsEndpoint is each project's Prometheus metrics endpoint and the
	// metrics keys that read it (EXC-657).
	MetricsEndpoint Feature = "metricsendpoint"
	// LogRetention keeps each project's logs for its plan's period: provisioning
	// labels project namespaces with their plan and clamps log searches (EXC-659).
	LogRetention Feature = "logretention"
	// LogDrains forwards a project's logs to Datadog or an HTTPS endpoint its
	// Admins configure, through the log-forwarder pod (EXC-658).
	LogDrains Feature = "logdrains"
	// AuthOAuth is end-user Google and GitHub sign-in for customers' apps:
	// provider settings, redirect URLs and the new-user switch (EXC-662).
	AuthOAuth Feature = "authoauth"
	// AuthOTP is end-user sign-in by emailed link or eight-digit code: the
	// project's switch for it and the sign-in policy it shares with AuthOAuth.
	AuthOTP Feature = "authotp"
	// AuthUser is end-user account self-service: metadata, profile and email
	// change, sign-out scopes, and Studio's per-user details and delete.
	AuthUser Feature = "authuser"
	// AuthGuest is end-user guest accounts (no address, role guest) and the
	// is_guest claim. The token sub is the account id with or without it.
	AuthGuest Feature = "authguest"
	// AuthMFA is end-user TOTP factors, recovery codes and the aal claim:
	// the project's switch and its per-project key in the vault.
	AuthMFA Feature = "authmfa"
	// HostMetrics is single-host monitoring: the host and every container
	// sampled into history, alerts and notices, and Studio's Host page (EXC-670).
	HostMetrics Feature = "hostmetrics"
	// SitesServer is server-rendered sites: a site of kind server runs its
	// build's Worker code beside its assets (ADR 0045, EXC-661). Needs Sites.
	SitesServer Feature = "sitesserver"
	// AuthHooks is end-user auth hooks: signed HTTPS calls the auth service
	// makes to the project's own endpoints (custom claims, sign-up, mail).
	AuthHooks Feature = "authhooks"
	// DBAllowList is the per-project list of addresses that may reach the
	// public database port, and its Studio card and MCP tools (EXC-665).
	DBAllowList Feature = "dballowlist"
	// DBGuard is per-database blocked addresses: administrators ban client
	// addresses at one database's public port, rendered as a Cilium deny list,
	// with its Studio card and MCP tool (EXC-923). Needs DB_EDGE_DATAPATH=cilium.
	DBGuard Feature = "dbguard"
	// DBGuardAuto lets the platform ban an address by itself: after enough failed
	// logins or new connections from one address at one database, in dry-run until
	// the owner turns enforcement on (EXC-923). Needs DBGuard and Loki.
	DBGuardAuto Feature = "dbguardauto"
	// DBReadAddress is a database's read-only address to its replicas, internal
	// and on its own public port, and its Studio card (EXC-666).
	DBReadAddress Feature = "dbreadaddress"
	// DBReadRole points the read address at a SELECT-only login, hands that
	// login to Admins, and makes a password rotation end the sessions opened
	// with the old password on every copy (EXC-675).
	DBReadRole Feature = "dbreadrole"
	// DBHA is per-database high availability: the copies a database runs, chosen
	// per database, with a read-only login and replicas (EXC-904). Off, a database
	// runs the copies its plan names, as before.
	DBHA Feature = "dbha"
	// DBCopy is copying a database into a new project from now, its latest
	// backup or a time, in Studio and the API (EXC-667).
	DBCopy Feature = "dbcopy"
	// MajorUpgrade moves a project's Postgres database to a newer major
	// version after a forced backup, and its Studio card (EXC-668).
	MajorUpgrade Feature = "majorupgrade"
	// TemplateCatalog is the self-managed service catalog beside the starter templates (EXC-669).
	TemplateCatalog Feature = "templatecatalog"
	// HostLogs is a single host's stored log search: provisioning ships the
	// project containers' output to the bundled Loki (EXC-672).
	HostLogs Feature = "hostlogs"
	// SingleHostBuilds runs git builds of sites on a single Docker or Podman
	// host, under the sandbox runtime behind the build egress proxy (EXC-671).
	SingleHostBuilds Feature = "singlehostbuilds"
	// AppGitBuilds is building apps from a git push under gVisor (EXC-547,
	// ADR 0037 phase 2): each plan's app build limits and, later, the app's
	// git source, builds and logs.
	AppGitBuilds Feature = "appgitbuilds"
	// LogDeletion removes a deleted project's stored log lines from Loki (EXC-678).
	LogDeletion Feature = "logdeletion"
	// S3 is the S3-compatible storage endpoint, its access keys and their
	// Studio tab and MCP tools (EXC-630, ADR 0044).
	S3 Feature = "s3"
	// SitePreviews is a preview per branch or pull request of a site connected
	// to git, at its own unguessable hostname, removed with its branch or PR (EXC-660).
	SitePreviews Feature = "sitepreviews"
	// AppPreviews is a preview per pull request of an app connected to git, run as a small
	// container at its own unguessable hostname and removed with its pull request (EXC-660).
	// It needs appgitbuilds too.
	AppPreviews Feature = "apppreviews"
	// FunctionInvoke is MCP's invoke_function. It is not a safeguard: code deployed to
	// a project's functions can already read that project's function secrets and
	// database URL and return them through its error text or logs. The flag only
	// removes one convenient way of running such code from the agent (EXC-684).
	FunctionInvoke Feature = "functioninvoke"
	// ProxyBlock refuses an app that is a proxy or VPN node at create, update
	// and deploy (EXC-755). Unlike the features above it is on unless switched off.
	ProxyBlock Feature = "proxyblock"
	// SignupGuard refuses disposable and throwaway mail at account creation and
	// limits sign-ups per network (EXC-755). On unless switched off.
	SignupGuard Feature = "signupguard"
	// OneTimeCredentials shows a database password once, at creation and at a
	// reset, and never returns it again: the credentials route carries no
	// password and the connection string a template (EXC-759).
	OneTimeCredentials Feature = "onetimecredentials"
	// WALArchiveAlert raises a platform alert, mailed to the platform admins,
	// when a database's WAL archiving has been failing too long or a project's
	// backup credential cannot be renewed (EXC-784). On unless switched off.
	WALArchiveAlert Feature = "walarchivealert"
	// FreeWALUpload makes a Free database ship its WAL hourly even when idle,
	// where other plans keep the operator's five minutes (EXC-784). On unless
	// switched off.
	FreeWALUpload Feature = "freewalupload"
	// AppRuntimeLogin hands a project's apps and functions a login of their
	// own instead of the database owner's, which can create and change logins
	// on Postgres 16 and later (EXC-765). On unless switched off.
	AppRuntimeLogin Feature = "appruntimelogin"
	// FunctionHTMLGuard serves a function's HTML, XHTML and SVG answers as plain
	// text on the shared API origin, so no fake page is served from the
	// platform's host (EXC-810). On unless switched off.
	FunctionHTMLGuard Feature = "functionhtmlguard"
	// MCPConfirm makes MCP's destructive tools (delete_app, delete_function,
	// delete_site, delete_function_secret, revoke_publishable_key,
	// revoke_s3_key) do nothing on the first call and answer with what would be
	// destroyed plus a short-lived token; only a second call with the token
	// destroys it. On unless switched off.
	MCPConfirm Feature = "mcpconfirm"
	// AppImagePin deploys a customer app by the digest its image resolved to
	// and runs it with imagePullPolicy IfNotPresent, so a pod restart never
	// asks the registry again (EXC-839). Off: apps are rendered as before.
	AppImagePin Feature = "appimagepin"
	// CrashLoopGuard stops a customer app that keeps crashing (scales it to
	// zero with a recorded reason Studio shows) and only alerts for a
	// database that does (EXC-839).
	CrashLoopGuard Feature = "crashloopguard"
	// SuspensionEmails mails the account holder when an admin suspends the
	// account: the rule, what was stopped and how to appeal (EXC-841). Off, a
	// suspension is silent as before.
	SuspensionEmails Feature = "suspensionemails"
	// SelfHeal makes a failed operation heal itself: a backup purge left in
	// BACKUPS_PENDING_DELETE is retried with backoff, a stuck pause or resume is
	// retried on every plan and with auto-pause off, staff are alerted when a
	// retry keeps failing, and the customer is told "we are retrying
	// automatically" instead of being asked to retry (EXC-873). Off: only the
	// admin purge route and auto-pause's own sweep retry, as before.
	SelfHeal Feature = "selfheal"
	// NetMeter measures each customer app's network rx/tx once a minute (kubelet
	// counters on Kubernetes, engine counters on a single host) into per-app
	// history, the input of behaviour-based abuse review (EXC-844). It only
	// measures; it never stops anything. Off: nothing is read or stored.
	NetMeter Feature = "netmeter"
	// LimitedTrial makes a new account limited until it is verified through its
	// GitHub account: the trust state, the resolver that answers it, and later
	// the verify flow and its limits (EXC-899). Off: every account behaves as full.
	LimitedTrial Feature = "limitedtrial"
	// BehaviourReview judges what the net meter measured: sustained egress, relay
	// symmetry and volume per app and per owner, written as reviews for a person
	// to look at in the admin console (EXC-844). It never stops or limits an app.
	// Needs NetMeter for data. Off: nothing is evaluated or stored.
	BehaviourReview Feature = "behaviourreview"
	// AdminAnalytics is the analytics tabs of the admin console (Users, Abuse,
	// Traffic, Storage) and the read-only routes under /api/admin/analytics
	// (EXC-898). Staff-only; off: the routes answer 404 and the tabs are absent.
	AdminAnalytics Feature = "adminanalytics"
	// Credits is the credit ledger: the sign-up credit, admin grants, the
	// balance in Studio and the statement (EXC-866). Off: no route, no
	// sweeper, no grant, and Studio shows today's Usage page.
	Credits Feature = "credits"
	// PlanBudget is the CPU/RAM/disk budget of a plan: every step that grows an
	// org's services is admitted against it under the org lock, and refused with
	// a 409 naming what is left (EXC-901). Off: no budget is read or enforced.
	PlanBudget Feature = "planbudget"
	// CreditBurn is usage metering: every five minutes what an org reserves is
	// sampled, and every settled hour is drawn from its credit (EXC-866). Needs
	// Credits and PlanBudget, and refuses to start without them. Off: nothing is
	// sampled or billed, and a credit lot expires by the clock.
	CreditBurn Feature = "creditburn"
	// FreeLimits holds apps to their plan's limits: an outbound bandwidth cap and
	// an optional ban on WebSocket upgrades at the public route (EXC-899). Free
	// is capped whether or not the owner is verified. Off: no app is limited.
	FreeLimits Feature = "freelimits"
	// MaintenanceUpdates rolls Postgres databases on Kubernetes onto
	// the catalogue's newest image of their own major inside their weekly
	// maintenance window, through the operator's rolling update, and puts the
	// old image back when the new one does not serve (EXC-751). Never changes a
	// major. Off: nothing is updated automatically.
	MaintenanceUpdates Feature = "maintenanceupdates"
	// AppDiskRWOP makes a new app disk ReadWriteOncePod, so the scheduler itself
	// refuses to run a second pod on the volume while the first is still
	// terminating (EXC-917). The storage class must support it (a CSI driver;
	// local-path does). Existing disks keep their mode until they are copied.
	AppDiskRWOP Feature = "appdiskrwop"
	// AppDiskPreparedSwitch gets everything ready before an app with a disk
	// switches, so the gap while its one writer is swapped is only the stop and
	// the start: the new image is pulled on the node, or the new container made,
	// while the old copy still serves (EXC-917). Off: the old copy stops first.
	AppDiskPreparedSwitch Feature = "appdiskpreparedswitch"
	// AccessKeys makes a new personal access token an access key: a public ID
	// beside a secret shown once (EXC-763). Off: new tokens stay "excb_"
	// bearer tokens. Keys already minted keep authenticating either way.
	AccessKeys Feature = "accesskeys"
	// ProjectStoreShadow reads the project container and the database row side by
	// side wherever a container fact is read, and reports every column that
	// differs (EXC-764 R2). It never changes an answer. Off: nothing is compared.
	ProjectStoreShadow Feature = "projectstoreshadow"
	// AttackView is the admin console's Network tab and GET
	// /api/admin/network/attacks: who hit which database, from Hubble flows and
	// failed database logins in Loki (EXC-924). Staff-only; off: 404 and no tab.
	AttackView Feature = "attackview"
	// DBIsolate is the platform admin's "isolate / restore" of a database under
	// attack: its Services move to the quarantine address and its name gets its
	// own DNS record (EXC-921). By hand only, never automatic. Staff-only; off:
	// the routes answer 404 and Studio shows no button.
	DBIsolate Feature = "dbisolate"
	// ReadReplicas is the routes that list and create a database's read replicas (EXC-956). Off: 404. A replica
	// cannot stream yet, so nothing may turn it on usefully until the replica build lands.
	ReadReplicas Feature = "readreplicas"
	// MultiDatabase lets a project container hold more than one database, each in its own namespace (EXC-946,
	// ADR 0047 P7). Off: a container's second database is refused as it always was. Boot refuses it on until
	// the namespace lifecycle for a second database exists.
	MultiDatabase Feature = "multidatabase"
	// FailedRetry is POST /api/provision/{projectId}/retry: a project whose
	// database failed to build and was rolled back builds it again, keeping its
	// id, namespace and address, and Studio's "Try again" on it (EXC-762).
	FailedRetry Feature = "failedretry"
	// ProjectContainers opens the project container API: create a project empty,
	// list what it holds, delete an empty one (EXC-764 P4). Off: no route is mounted
	// and a prj- id is an unknown project everywhere.
	ProjectContainers Feature = "projectcontainers"
	// DocumentDBRealtime is realtime on DocumentDB projects (EXC-929): new
	// DocumentDB projects decode logically, log whole old documents and run a
	// document watcher; an existing one is set up by an explicit step that may
	// restart its database once on a single host. Off: nothing is set up and
	// no document watcher is started.
	DocumentDBRealtime Feature = "documentdbrealtime"
	// TunnelTemplate is the Cloudflare Tunnel connector template: a customer's
	// own cloudflared beside their database, dialling out only (EXC-926).
	TunnelTemplate Feature = "tunneltemplate"
	// DocumentDBEngine serves a DocumentDB project to the engine as a document
	// database (EXC-930): provisioning files the engine's own Mongo login, the
	// gateway address and CA beside the project's Postgres record, and the vault
	// answers the engine with it once the project declares its collections. Off:
	// no login or record is made, and the engine keeps reading the Postgres
	// record, as before.
	DocumentDBEngine Feature = "documentdbengine"
	// FunctionRuntimeDocker runs each project's edge-function runtime as a gVisor
	// container on a single host, the counterpart of the cluster's per-project
	// Deployment (EXC-965). Off: a single host runs no function runtime. On without
	// gVisor on the engine, functions answer 503 and nothing runs unsandboxed.
	FunctionRuntimeDocker Feature = "functionruntimedocker"
	// AppBlueGreen lets an app deploy blue-green: the new version starts beside the old, all copies ready, one
	// switch moves the traffic, and the old copies stay warm for a while (EXC-918). Kubernetes only for now.
	AppBlueGreen Feature = "app_blue_green"
	// AppSurgeBilling bills the second set of copies a blue-green switch keeps warm, for the time it runs, with the app's
	// CPU and RAM at CREDIT_SURGE_PRICE_PERCENT of their price (EXC-918). Off: warm copies are not recorded or billed,
	// and the server refuses to start with FEATURE_CREDITBURN and FEATURE_APP_BLUE_GREEN on without it.
	AppSurgeBilling Feature = "app_surge_billing"
	// AppCanary lets an app deploy as a canary: a few copies of the new version take a share of the traffic beside
	// the serving ones until a promote (the blue-green switch) or an abort (EXC-919). Needs AppBlueGreen.
	AppCanary Feature = "app_canary"
	// DBIPv6 gives each public database an IPv6 address of its own beside the
	// shared IPv4 one, with its AAAA record (EXC-925). Needs a dual-stack
	// cluster; off: Services, the endpoint API and Studio are as before.
	DBIPv6 Feature = "dbipv6"
	// SSHBastion is free outside database access through our own SSH server,
	// forwarding only, reached with keys users register in Studio (EXC-966).
	// Kubernetes only: v1 ships no bastion on a single host. Off: no route is
	// mounted and nothing listens.
	SSHBastion Feature = "sshbastion"
	// QueryActivity is the "why is it slow" view: a project's running sessions, who waits on whom, a plan for one
	// statement and cancelling a session (EXC-739). Postgres only. Off: no route is mounted.
	QueryActivity Feature = "queryactivity"
	// IAMShadow checks every request against the policy decision after it has been answered and
	// counts where the two differ (EXC-978). It never changes a status, header or body. Off: no work is done.
	IAMShadow Feature = "iamshadow"
	// IAM lets a request carry a service account (EXC-977, EXC-444 phase 5). A service account key
	// authenticates, and every route refuses it until a route's row says yes. Off: its keys are unknown keys and
	// no service account table is read.
	IAM Feature = "iam"
	// IAMEnforce lets the policy decision answer every request before its handler (EXC-979). Off: nothing
	// is read and every answer is as before. Separate from IAM, which only lets service account keys in.
	IAMEnforce Feature = "iamenforce"
	// StudioV2 is the cloud-console layout of Studio: new top bar, navigation
	// and shared tables. Frontend only; the server just reports it (EXC-762).
	StudioV2 Feature = "studio_v2"
)

// All is every declared feature; Studio is told the state of each.
func All() []Feature {
	return []Feature{MCP, Pipeline, AppStorage, MySQL, MySQLPITR, SlowQueries, Backfill, RequestMetrics, Advisors, MetricsEndpoint, LogRetention, LogDrains, AuthOAuth, AuthOTP, AuthUser, AuthGuest, HostMetrics, SitesServer, AuthHooks, AuthMFA, DBAllowList, DBGuard, DBReadAddress, DBReadRole, DBHA, DBCopy, MajorUpgrade, TemplateCatalog, HostLogs, SingleHostBuilds, AppGitBuilds, LogDeletion, S3, SitePreviews, AppPreviews, ProxyBlock, SignupGuard, OneTimeCredentials, WALArchiveAlert, FreeWALUpload, FunctionInvoke, StudioV2, AppRuntimeLogin, MCPConfirm, FunctionHTMLGuard, AppImagePin, CrashLoopGuard, SuspensionEmails, SelfHeal, NetMeter, LimitedTrial, BehaviourReview, AdminAnalytics, Credits, PlanBudget, CreditBurn, FreeLimits, MaintenanceUpdates, AccessKeys, ProjectStoreShadow, AttackView, FailedRetry, ProjectContainers, AppDiskRWOP, TunnelTemplate, DocumentDBEngine, FunctionRuntimeDocker, AppDiskPreparedSwitch, DocumentDBRealtime, DBIsolate, DBIPv6, ReadReplicas, DBGuardAuto, AppBlueGreen, AppSurgeBilling, AppCanary, MultiDatabase, SSHBastion, QueryActivity, IAMShadow, IAM, IAMEnforce}
}

type Flags interface {
	Enabled(ctx context.Context, feature Feature) bool
}

// Static is decided once at startup, the same for every caller.
type Static struct {
	on map[Feature]bool
}

// NewStatic switches on the named features; an undeclared name stays off.
func NewStatic(on ...Feature) Static {
	declared := map[Feature]bool{}
	for _, feature := range All() {
		declared[feature] = true
	}
	enabled := map[Feature]bool{}
	for _, feature := range on {
		if declared[feature] {
			enabled[feature] = true
		}
	}
	return Static{on: enabled}
}

func (s Static) Enabled(_ context.Context, feature Feature) bool {
	return s.on[feature]
}

// Enabled treats missing flags as everything off.
func Enabled(ctx context.Context, flags Flags, feature Feature) bool {
	return flags != nil && flags.Enabled(ctx, feature)
}

// Snapshot is the state of every declared feature, keyed by name.
func Snapshot(ctx context.Context, flags Flags) map[string]bool {
	out := make(map[string]bool, len(All()))
	for _, feature := range All() {
		out[string(feature)] = Enabled(ctx, flags, feature)
	}
	return out
}

// Require answers a route of a feature that is off exactly as an unmounted route.
func Require(flags Flags, feature Feature) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !Enabled(r.Context(), flags, feature) {
				http.NotFound(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RequireAny answers a route as unmounted unless at least one of the features is on.
func RequireAny(flags Flags, anyOf ...Feature) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for _, feature := range anyOf {
				if Enabled(r.Context(), flags, feature) {
					next.ServeHTTP(w, r)
					return
				}
			}
			http.NotFound(w, r)
		})
	}
}

// WhenOn applies middleware only while the feature is on, decided per request.
func WhenOn(flags Flags, feature Feature, middleware func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return WhenAnyOn(flags, []Feature{feature}, middleware)
}

// WhenAnyOn applies middleware while any of the features is on, decided per request.
func WhenAnyOn(flags Flags, anyOf []Feature, middleware func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		gated := middleware(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for _, feature := range anyOf {
				if Enabled(r.Context(), flags, feature) {
					gated.ServeHTTP(w, r)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}
