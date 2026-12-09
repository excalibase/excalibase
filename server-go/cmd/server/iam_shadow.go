package main

import (
	"database/sql"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/iam/decision"
	"github.com/excalibase/provisioning-poc/internal/iam/enforce"
	"github.com/excalibase/provisioning-poc/internal/iam/shadow"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/readiness"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// newIAMShadow is the shadow check over the platform store, which reads the
// org that owns each resource and the caller's attachments. A store that holds
// neither (the file store) has nothing to check against, so none is mounted.
// The flag is read on every request, so the check does nothing while it is off.
func newIAMShadow(store any, flags features.Flags) *shadow.Shadow {
	directory, hasDirectory := store.(decision.Directory)
	grants, hasGrants := store.(iam.GrantSource)
	if !hasDirectory || !hasGrants {
		return nil
	}
	return shadow.New(shadow.Options{Flags: flags, Directory: directory, Grants: grants, PoolStats: poolStatsOf(store)})
}

// newIAMEnforce is the enforcing gate over the platform store, the same reads the shadow check makes.
// A store that cannot answer them (the file store) still gets a gate, which refuses every request while the
// flag is on: a flag that is on never runs without the decision. The flag is read on every request.
func newIAMEnforce(store any, flags features.Flags) *enforce.Gate {
	directory, _ := store.(decision.Directory)
	grants, _ := store.(iam.GrantSource)
	return enforce.New(enforce.Options{Flags: flags, Directory: directory, Grants: grants})
}

// newEnforcement is the enforcing gate and the standing of a connector or a creator for work that runs with no
// request (builds, key sweeps): that standing answers from the same gate's policies while the flag is on, and
// from the role while it is off.
func newEnforcement(sqlStore storage.PlatformStore, instances storage.InstanceStore, flags features.Flags) (*enforce.Gate, custommw.DeployTokenStanding) {
	gate := newIAMEnforce(sqlStore, flags)
	return gate, custommw.DeployTokenStanding{Users: sqlStore, Instances: instances, Orgs: sqlStore, Policies: gate, Flags: flags}
}

// The gate is the policy source of the SSH tunnel authorizer: with the flag on, a tunnel opens by the person's
// policies and never by their role.
var _ service.SSHPolicy = (*enforce.Gate)(nil)

// poolStatsOf reads the platform pool the check shares with the requests, so the check
// can step aside while the pool is busy; nil for a store that has none.
func poolStatsOf(store any) func() sql.DBStats {
	pool, ok := store.(interface{ DB() *sql.DB })
	if !ok || pool.DB() == nil {
		return nil
	}
	return pool.DB().Stats
}

// shutdownDrain is the first step of a stop: the shadow check stops before the
// platform store closes under it, then readiness fails.
func shutdownDrain(ready *readiness.Checker, check *shadow.Shadow) func() {
	return func() {
		if check != nil {
			check.Close()
		}
		ready.Drain()
	}
}
