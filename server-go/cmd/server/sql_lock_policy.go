package main

import (
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/schema"
)

// sqlLockPolicy is how long SQL run from Studio, the REST API or MCP waits
// for a lock, and how often it is retried.
func sqlLockPolicy(cfg config.AppConfig) schema.LockPolicy {
	policy := schema.DefaultLockPolicy()
	policy.Timeout, policy.Retries = cfg.SQLLockTimeout, cfg.SQLLockRetries
	return policy
}
