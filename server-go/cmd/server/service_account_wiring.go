package main

import (
	"github.com/excalibase/provisioning-poc/internal/auth"
)

// serviceAccountKeys is the store's service account key lookup; a store without one refuses every such key.
func serviceAccountKeys(store routerStores) auth.ServiceAccountKeyLookup {
	lookup, _ := store.(auth.ServiceAccountKeyLookup)
	return lookup
}
