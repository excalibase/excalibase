package config

import (
	"os"
	"slices"

	"github.com/excalibase/provisioning-poc/internal/features"
)

// featureEnv names the variable that turns each dark feature on (EXC-554);
// the chart sets it from features.<name>.
var featureEnv = map[features.Feature]string{
	features.MySQLPITR:       "FEATURE_MYSQLPITR",
	features.SlowQueries:     "FEATURE_SLOWQUERIES",
	features.Backfill:        "FEATURE_BACKFILL",
	features.RequestMetrics:  "FEATURE_REQUESTMETRICS",
	features.Advisors:        "FEATURE_ADVISORS",
	features.MetricsEndpoint: "FEATURE_METRICSENDPOINT",
	features.LogRetention:    "FEATURE_LOGRETENTION",
	features.LogDrains:       "FEATURE_LOGDRAINS",
	features.AuthOAuth:       "FEATURE_AUTHOAUTH",
	features.AuthOTP:         "FEATURE_AUTHOTP",
	features.AuthUser:        "FEATURE_AUTHUSER",
	features.AuthGuest:       "FEATURE_AUTHGUEST",
	features.AuthMFA:         "FEATURE_AUTHMFA",
	features.HostMetrics:     "FEATURE_HOSTMETRICS",
	features.SitesServer:     "FEATURE_SITESSERVER",
	features.AuthHooks:       "FEATURE_AUTHHOOKS",
	features.DBAllowList:     "FEATURE_DBALLOWLIST",
	features.DBGuard:         "FEATURE_DBGUARD",
	features.DBGuardAuto:     "FEATURE_DBGUARDAUTO",
	features.DBReadAddress:   "FEATURE_DBREADADDRESS",
	features.DBReadRole:      "FEATURE_DBREADROLE",
	features.DBHA:            "FEATURE_DBHA",
	features.DBCopy:          "FEATURE_DBCOPY",
	features.MajorUpgrade:    "FEATURE_MAJORUPGRADE",
	features.TemplateCatalog: "FEATURE_TEMPLATECATALOG",
	// Single-host only (the compose file); Kubernetes builds do not read it.
	features.SingleHostBuilds:      "FEATURE_SINGLEHOSTBUILDS",
	features.AppGitBuilds:          "FEATURE_APPGITBUILDS",
	features.LogDeletion:           "FEATURE_LOGDELETION",
	features.S3:                    "FEATURE_S3",
	features.SitePreviews:          "FEATURE_SITEPREVIEWS",
	features.AppPreviews:           "FEATURE_APPPREVIEWS",
	features.StudioV2:              "FEATURE_STUDIO_V2",
	features.FunctionInvoke:        "FEATURE_FUNCTIONINVOKE",
	features.AppImagePin:           "FEATURE_APPIMAGEPIN",
	features.CrashLoopGuard:        "FEATURE_CRASHLOOPGUARD",
	features.SuspensionEmails:      "FEATURE_SUSPENSIONEMAILS",
	features.SelfHeal:              "FEATURE_SELFHEAL",
	features.NetMeter:              "FEATURE_NETMETER",
	features.LimitedTrial:          "FEATURE_LIMITEDTRIAL",
	features.BehaviourReview:       "FEATURE_BEHAVIOURREVIEW",
	features.AdminAnalytics:        "FEATURE_ADMINANALYTICS",
	features.Credits:               "FEATURE_CREDITS",
	features.PlanBudget:            "FEATURE_PLANBUDGET",
	features.CreditBurn:            "FEATURE_CREDITBURN",
	features.FreeLimits:            "FEATURE_FREELIMITS",
	features.MaintenanceUpdates:    "FEATURE_MAINTENANCEUPDATES",
	features.AccessKeys:            "FEATURE_ACCESSKEYS",
	features.ProjectStoreShadow:    "FEATURE_PROJECTSTORESHADOW",
	features.AttackView:            "FEATURE_ATTACKVIEW",
	features.FailedRetry:           "FEATURE_FAILEDRETRY",
	features.ProjectContainers:     "FEATURE_PROJECTCONTAINERS",
	features.AppDiskRWOP:           "FEATURE_APP_DISK_RWOP",
	features.TunnelTemplate:        "FEATURE_TUNNELTEMPLATE",
	features.DocumentDBEngine:      "FEATURE_DOCUMENTDBENGINE",
	features.DocumentDBRealtime:    "FEATURE_DOCUMENTDB_REALTIME",
	features.FunctionRuntimeDocker: "FEATURE_FUNCTIONRUNTIMEDOCKER",
	features.AppDiskPreparedSwitch: "FEATURE_APP_DISK_PREPARED_SWITCH",
	features.DBIsolate:             "FEATURE_DBISOLATE",
	features.AppBlueGreen:          "FEATURE_APP_BLUE_GREEN",
	features.AppSurgeBilling:       "FEATURE_APP_SURGE_BILLING",
	features.AppCanary:             "FEATURE_APP_CANARY",
	features.ReadReplicas:          "FEATURE_READREPLICAS",
	features.DBIPv6:                "FEATURE_DBIPV6",
	features.MultiDatabase:         "FEATURE_MULTI_DATABASE",
	features.SSHBastion:            "FEATURE_SSHBASTION",
	features.QueryActivity:         "FEATURE_QUERYACTIVITY",
	features.IAMShadow:             "FEATURE_IAMSHADOW",
	features.IAM:                   "FEATURE_IAM",
	features.IAMEnforce:            "FEATURE_IAMENFORCE",
	features.AccountDelete:         "FEATURE_ACCOUNTDELETE",
}

// defaultOn are the features that are on until their variable says "false":
// the request charts, because monitoring ships on and the admin Traffic module
// reads them (EXC-898); they sample nothing until REQUEST_METRICS_TARGETS names
// the pods to read.
var defaultOn = map[features.Feature]bool{
	features.RequestMetrics: true,
}

// loadDarkFeatures reads once at startup; only the exact value "true" turns a
// dark feature on, and only the exact value "false" turns a default-on one off.
func loadDarkFeatures() []features.Feature {
	var on []features.Feature
	for _, feature := range features.All() {
		value := os.Getenv(featureEnv[feature])
		if value == "true" || (defaultOn[feature] && value != "false") {
			on = append(on, feature)
		}
	}
	return on
}

// Features is the flags feature code asks; nothing else reads DarkFeatures.
// Host monitoring and host logs read a Docker or Podman host, so they are off
// on Kubernetes, which keeps logs in the chart's Loki. On a single host, log
// drains forward what host logs store, so they need it.
func (c AppConfig) Features() features.Flags {
	on := make([]features.Feature, 0, len(c.DarkFeatures))
	for _, feature := range c.DarkFeatures {
		if c.availableHere(feature) {
			on = append(on, feature)
		}
	}
	return features.NewStatic(on...)
}

func (c AppConfig) availableHere(feature features.Feature) bool {
	singleHost := c.ProvisionerMode == "docker"
	switch feature {
	case features.HostMetrics:
		return singleHost
	case features.CrashLoopGuard:
		// It reads container restarts from the Kubernetes API; Docker and Podman have no such source.
		return !singleHost
	case features.MaintenanceUpdates:
		// A single host runs the official image under a floating tag, with no
		// operator to roll replicas or switch over a primary, so there is no
		// rolling update to hand the change to (EXC-751).
		return !singleHost
	case features.SSHBastion:
		// v1 ships no bastion on a single host: the host's own sshd and loopback ports already give ssh -L (EXC-966).
		return !singleHost
	case features.LogDrains:
		return !singleHost || c.HostLogsAvailable()
	case features.AppCanary:
		// A canary is a blue-green deploy that stops half way. Its extra copies are billed as a surge, so
		// an install that burns credit without surge billing runs none rather than give compute away (EXC-919).
		return slices.Contains(c.DarkFeatures, features.AppBlueGreen) &&
			(!slices.Contains(c.DarkFeatures, features.CreditBurn) || slices.Contains(c.DarkFeatures, features.AppSurgeBilling))
	default:
		return true
	}
}

// HostLogsAvailable is a single host's stored log search. It needs the bundled
// Loki, so it stays off until HOST_LOGS_LOKI_URL names one, and a Kubernetes
// install keeps its logs in the chart's Loki instead.
func (c AppConfig) HostLogsAvailable() bool {
	return c.ProvisionerMode == "docker" && c.HostLogs.LokiURL != ""
}
