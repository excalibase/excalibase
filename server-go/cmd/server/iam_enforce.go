package main

import (
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/iam/decision"
	"github.com/excalibase/provisioning-poc/internal/iam/enforce"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/readiness"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// newIAMEnforce is the gate that lets the policy decision answer every request, over the platform store: it reads
// the org that owns each resource and the caller's attachments. A store that cannot answer those gets a gate that
// refuses every request: the decision never runs without its reads.
func newIAMEnforce(store any) *enforce.Gate {
	directory, _ := store.(decision.Directory)
	grants, _ := store.(iam.GrantSource)
	return enforce.New(enforce.Options{Directory: directory, Grants: grants})
}

// newEnforcement is the gate and the standing of a connector or a creator for work that runs with no request
// (builds, key sweeps): that standing answers from the same gate's policies.
func newEnforcement(sqlStore storage.PlatformStore, instances storage.InstanceStore) (*enforce.Gate, custommw.DeployTokenStanding) {
	gate := newIAMEnforce(sqlStore)
	return gate, custommw.DeployTokenStanding{Users: sqlStore, Instances: instances, Orgs: sqlStore, Policies: gate}
}

// The gate is the policy source of the SSH tunnel authorizer: a tunnel opens by the person's policies and never
// by their role.
var _ service.SSHPolicy = (*enforce.Gate)(nil)

// shutdownDrain is the first step of a stop: readiness fails.
func shutdownDrain(ready *readiness.Checker) func() {
	return func() { ready.Drain() }
}
