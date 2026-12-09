package main

import "github.com/excalibase/provisioning-poc/internal/handler"

// wireProvisioningLookups gives the provision list the reads it filters by: the suspended owners, and where
// the store can say it, which container holds each database (what a policy-filtered list is decided by).
func wireProvisioningLookups(h *handler.ProvisioningHandler, store any, suspended handler.SuspendedOrgsLookup) {
	h.SetSuspendedOrgs(suspended)
	if containers, ok := store.(handler.DatabaseContainers); ok {
		h.SetDatabaseContainers(containers)
	}
}
