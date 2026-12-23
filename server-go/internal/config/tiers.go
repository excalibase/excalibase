package config

import (
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

type TierConfig struct {
	// Version is the stored row's edit count, 0 for a built-in; a tier edit
	// sent from an older version is refused (EXC-620).
	Version     int
	MaxProjects int
	Instances   int
	// MaxCopies is the most copies one database on the plan may run (EXC-952).
	MaxCopies int
	// MaxReplicas is how many read replicas one database on the plan may have (EXC-956).
	MaxReplicas int
	// MaxConnections is what the plan's database allows in max_connections;
	// 0 names none, which is Postgres's own 100 (see ConnectionLimit).
	MaxConnections int
	StorageSize    string
	// MaxStorageSize is the largest disk a project on the tier may grow to;
	// StorageSize is the disk it starts with (EXC-492).
	MaxStorageSize string
	// MaxAppDiskSize is the largest disk one app may have, in whole
	// gibibytes; "0Gi" offers none (EXC-523). An admin edits it with the plan.
	MaxAppDiskSize string
	// MaxApps is how many apps one project may hold; 0 offers none (EXC-524).
	// Existing apps above it after a downgrade are kept; only new ones are refused.
	MaxApps int
	// MaxAppPreviews is how many live pull request previews one project may hold across its apps (EXC-660); 0 offers none.
	// Owner 2026-12-02: Free 1, Standard 3.
	MaxAppPreviews int
	Memory         string
	CPU            string
	BackupEnabled  bool
	// StatementTimeout caps how long a single query may run before Postgres
	// cancels it — the direct guard against a runaway query on a shared box.
	// Empty = no timeout (unbounded). Higher tiers get more headroom.
	StatementTimeout string
	// ArchiveTimeout is how long Postgres waits before it closes a WAL segment
	// that has writes and ships it to the object store (archive_timeout). Empty
	// keeps the operator's five minutes. A longer one bounds what an idle
	// database writes a day, and what a destroyed disk can lose (EXC-784).
	ArchiveTimeout string
	// TempFileLimit caps the temporary files one session may write (temp_file_limit), so that one big
	// sort cannot fill a small disk past the read-only mark (EXC-1046). Empty = no cap.
	TempFileLimit string
	// AutoPauseAfterDays pauses an ACTIVE project once nothing has touched it
	// for this many days (warning one day earlier). 0 = never auto-pause.
	AutoPauseAfterDays int
	// Sites is what one project's static sites may hold on the plan (EXC-620).
	Sites SiteTierLimits
	// SiteBuilds bound one git build of a site on the plan (EXC-354).
	SiteBuilds SiteBuildTierLimits
	// AppBuilds bound one git build of an app on the plan (EXC-547).
	AppBuilds AppBuildTierLimits
}

// SiteTierLimits bound a project's Sites. Files and file size start at
// Cloudflare's static-assets limits; the total keeps one upload off our disk.
// Sites above MaxSites after a downgrade are kept; only new ones are refused.
type SiteTierLimits struct {
	// MaxSites is how many sites one project may hold; 0 offers none.
	MaxSites       int
	MaxDeployBytes int64
	MaxFiles       int
	MaxFileBytes   int64
	// MaxDeploysPerHour is how many deploys one project may start in any hour.
	MaxDeploysPerHour int
	// MaxCustomDomains is how many custom domains one project's sites may hold (EXC-614);
	// Cloudflare includes 100 per zone and bills each one after.
	MaxCustomDomains int
	// MaxServerSites is how many of the sites may be server-rendered (EXC-661).
	MaxServerSites int
	// MaxServerBundleBytes bounds a server deploy's code, uncompressed; Cloudflare's own ceiling is 64 MiB.
	MaxServerBundleBytes int64
	// MaxServerCPUMillis and MaxServerSubrequests bound one request of a server site's code.
	MaxServerCPUMillis   int
	MaxServerSubrequests int
	// MaxPreviews is how many live branch and pull request previews one project may hold (EXC-660);
	// each is one Worker script on the account.
	MaxPreviews int
}

// serverSiteLimits are what a plan's server-rendered sites may use (EXC-661).
type serverSiteLimits struct {
	sites       int
	bundleBytes int64
	cpuMillis   int
	subrequests int
}

// siteLimits holds every plan to Cloudflare's per-deploy limits; plans differ in sites and deploy rate.
func siteLimits(maxSites, deploysPerHour, customDomains, previews int, server serverSiteLimits) SiteTierLimits {
	return SiteTierLimits{MaxSites: maxSites, MaxDeployBytes: 100 * mebibyte, MaxFiles: 20_000,
		MaxFileBytes: 25 * mebibyte, MaxDeploysPerHour: deploysPerHour, MaxCustomDomains: customDomains, MaxPreviews: previews,
		MaxServerSites: server.sites, MaxServerBundleBytes: server.bundleBytes,
		MaxServerCPUMillis: server.cpuMillis, MaxServerSubrequests: server.subrequests}
}

// CPUString returns CPU as configured (e.g. "0.5", "2"). Provided as a method
// so error messages don't leak the raw struct field name.
func (t TierConfig) CPUString() string { return t.CPU }

// DefaultMaxConnections is Postgres's own max_connections, which every database
// had until the smallest plan was given less (bug 56).
const DefaultMaxConnections = 100

// ConnectionLimit is the max_connections a new database on the plan is made with.
func (t TierConfig) ConnectionLimit() int {
	if t.MaxConnections > 0 {
		return t.MaxConnections
	}
	return DefaultMaxConnections
}

// freePlanMemory is the smallest plan's memory.
const freePlanMemory = "512Mi"

// MemoryString returns Memory as configured (e.g. "512Mi", "4Gi").
func (t TierConfig) MemoryString() string { return t.Memory }

// freeArchiveTimeout is Free's hourly upload of an idle database's WAL. Up to
// an hour of writes can be lost if the disk is destroyed; the owner accepted
// that on 2026-11-19 against 4.6 GB a day of WAL that filled two 5Gi disks
// when uploads failed (EXC-773).
const freeArchiveTimeout = "1h"

// Paid tiers run a primary plus standbys, one per node (the cluster requires
// the anti-affinity, and admission refuses a platform with too few nodes).
// Counts are odd on purpose: engines that elect by quorum need it.
var tiers = map[domain.TierType]TierConfig{
	domain.Free: {
		MaxProjects:    1,
		Instances:      1,
		MaxCopies:      1,
		MaxReplicas:    0,
		StorageSize:    "5Gi",
		MaxStorageSize: "5Gi",
		MaxAppDiskSize: "1Gi",
		MaxApps:        2,
		MaxAppPreviews: 1,
		Memory:         freePlanMemory,
		CPU:            "0.5",
		// 512Mi cannot hold 100 busy sessions (bug 56): Supabase allows 60 at
		// this size, the Neon and Amazon formula gives about 56.
		MaxConnections:     60,
		BackupEnabled:      true,
		StatementTimeout:   "15s",
		ArchiveTimeout:     freeArchiveTimeout,
		TempFileLimit:      "512MB",
		AutoPauseAfterDays: 7,
		Sites:              siteLimits(5, 30, 2, 2, serverSiteLimits{1, 10 * mebibyte, 50, 20}),
		SiteBuilds:         siteBuildLimits("2Gi", "5Gi", 10*60, 1),
		AppBuilds:          appBuildLimits(2000, "4Gi", "10Gi", 15*60, 1, "2Gi", 30),
	},
	domain.Standard: {
		MaxProjects:      5,
		Instances:        3,
		MaxCopies:        3,
		MaxReplicas:      1,
		StorageSize:      "50Gi",
		MaxStorageSize:   "500Gi",
		MaxAppDiskSize:   "20Gi",
		MaxApps:          5,
		MaxAppPreviews:   3,
		Memory:           "4Gi",
		CPU:              "2",
		BackupEnabled:    true,
		StatementTimeout: "30s",
		Sites:            siteLimits(20, 120, 5, 10, serverSiteLimits{3, 30 * mebibyte, 2000, 200}),
		SiteBuilds:       siteBuildLimits("4Gi", "10Gi", 20*60, 2),
		AppBuilds:        appBuildLimits(4000, "8Gi", "20Gi", 30*60, 2, "5Gi", 120),
	},
	domain.Enterprise: {
		MaxProjects:      0, // unlimited
		Instances:        5,
		MaxCopies:        3,
		MaxReplicas:      1,
		StorageSize:      "500Gi",
		MaxStorageSize:   "2Ti",
		MaxAppDiskSize:   "100Gi",
		MaxApps:          20,
		MaxAppPreviews:   10,
		Memory:           "16Gi",
		CPU:              "4",
		BackupEnabled:    true,
		StatementTimeout: "60s",
		Sites:            siteLimits(50, 300, 10, 25, serverSiteLimits{10, 30 * mebibyte, 2000, 200}),
		SiteBuilds:       siteBuildLimits("4Gi", "10Gi", 20*60, 2),
		AppBuilds:        appBuildLimits(4000, "8Gi", "20Gi", 30*60, 2, "5Gi", 300),
	},
}

func GetTierConfig(tier domain.TierType) (TierConfig, error) {
	tc, ok := tiers[tier]
	if !ok {
		return TierConfig{}, fmt.Errorf("unknown tier: %s", tier)
	}
	return tc, nil
}

// WithCopies is the plan with the database's own copy count in place of the
// plan's: every builder and admission check sizes a database from it, so one
// database's choice never reads the plan's count (EXC-952).
func (t TierConfig) WithCopies(copies int) TierConfig {
	t.Instances = copies
	return t
}
