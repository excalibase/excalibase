package config

import "fmt"

// A feature that cannot work without settings has no flag: the settings decide. Given, the feature is on; not given,
// it is not offered, UnofferedFeatures says which setting is missing, and nothing refuses to start.

// DBGuardOffered is whether blocked addresses are offered: Kubernetes with the Cilium datapath, as any other datapath
// would read the deny list as an allow list.
func (c AppConfig) DBGuardOffered() bool {
	return c.ProvisionerMode == "k8s" && c.DBEdgeDatapath == DBEdgeDatapathCilium
}

// DBGuardAutoOffered is whether the platform bans by itself: blocked addresses, and Loki to read failed logins from.
func (c AppConfig) DBGuardAutoOffered() bool {
	return c.DBGuardOffered() && c.LokiURL != ""
}

// DBIsolateOffered is whether a database under attack can be moved to the quarantine pool.
func (c AppConfig) DBIsolateOffered() bool {
	return c.ProvisionerMode == "k8s" && c.DBIsolation.PoolConfigured() && c.DBIsolation.DefaultPool != ""
}

// DBIPv6Offered is whether each public database gets its own IPv6 address: the four range settings and the DNS token
// for the AAAA record.
func (c AppConfig) DBIPv6Offered() bool {
	ranges := c.DBIPv6
	return c.ProvisionerMode == "k8s" && ranges.Prefix != "" && ranges.Pool != "" && ranges.NodeAddresses != "" &&
		ranges.MetalLBPool != "" && c.DBIsolation.DNSConfigured()
}

// ServerlessOffered is whether users may choose serverless: a Kubernetes install whose chart named a way for clients
// to reach the waker (SERVERLESS_WAKER_INGRESS=cilium). The warm pool and the waker are built under the same condition.
func (c AppConfig) ServerlessOffered() bool {
	return c.ProvisionerMode == "k8s" && ServerlessWakerIngress() == "cilium"
}

// FunctionRuntimeDockerOffered is whether a single host runs one function runtime per project: it names the runtime
// image and the secret that guards it.
func (c AppConfig) FunctionRuntimeDockerOffered() bool {
	return c.ProvisionerMode == provisionerModeDocker && c.DenoRuntimeImage != "" && c.DenoRuntimeSecret != ""
}

// S3Offered is whether S3 access keys are offered: file storage to keep objects in, and the public address the
// gateway answers on, which is what a key page tells S3 clients (the chart sets it with s3Gateway.enabled). Without
// the address a key would be issued with an empty endpoint (EXC-1075).
func (c AppConfig) S3Offered() bool {
	return c.FileStorage.Configured() && c.S3PublicURL != ""
}

// ServerSitesOffered is whether server-rendered sites are offered: sites are available and an outbound Worker is
// named to filter their egress. It is the condition sites.Service answers server sites by (EXC-1107).
func (c AppConfig) ServerSitesOffered() bool {
	return c.SitesAvailable() && c.Sites.OutboundWorker != ""
}

// Offers says whether the settings a named feature needs are given; the names are the MCP server's.
func (c AppConfig) Offers(need string) bool {
	switch need {
	case "appgitbuilds":
		return c.AppGitBuildsConfigured()
	case "dbguard":
		return c.DBGuardOffered()
	case "serverless":
		return c.ServerlessOffered()
	}
	return false
}

// UnofferedFeatures is one line for each feature of this platform that is not offered for want of a setting.
func (c AppConfig) UnofferedFeatures() []string {
	var lines []string
	add := func(feature, missing string) {
		lines = append(lines, fmt.Sprintf("%s is not offered: set %s", feature, missing))
	}
	if c.ProvisionerMode == "k8s" {
		if !c.DBGuardOffered() {
			add("blocked addresses", EnvDBEdgeDatapath+"=cilium")
		} else if !c.DBGuardAutoOffered() {
			add("automatic bans", "LOKI_URL")
		}
		if !c.DBIsolateOffered() {
			add("database isolation", "EXCALIBASE_DB_ISOLATION_POOL, _ADDRESS and _DEFAULT_POOL")
		}
		if !c.DBIPv6Offered() {
			add("IPv6 database addresses", "EXCALIBASE_DB_IPV6_PREFIX, _POOL, _NODE_ADDRESSES, _METALLB_POOL and EXCALIBASE_DB_ISOLATION_DNS_TOKEN, _DNS_ZONE_ID")
		}
	}
	if c.ProvisionerMode == "k8s" && !c.ServerlessOffered() {
		add("serverless databases", "SERVERLESS_WAKER_INGRESS=cilium (set by the chart when the cluster has Cilium)")
	}
	if c.FileStorage.Configured() && c.S3PublicURL == "" {
		add("S3 access keys", "S3_PUBLIC_URL (the chart sets it with s3Gateway.enabled)")
	}
	if c.SitesAvailable() && c.Sites.OutboundWorker == "" {
		add("server-rendered sites", "SITES_OUTBOUND_WORKER (the chart's sites.outboundWorker)")
	}
	if missing := c.AppGitBuildsMissing(); len(missing) > 0 {
		for _, setting := range missing {
			add("git builds of apps", setting)
		}
	}
	return lines
}
