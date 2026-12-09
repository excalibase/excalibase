package main

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/features"
)

// serviceAccountKeys is the store's service account key lookup; a store without one refuses every such key.
func serviceAccountKeys(store routerStores) auth.ServiceAccountKeyLookup {
	lookup, _ := store.(auth.ServiceAccountKeyLookup)
	return lookup
}

// iamEnabled reads FEATURE_IAM per request, so a request meets one consistent answer.
func iamEnabled(flags features.Flags) func(context.Context) bool {
	return func(ctx context.Context) bool { return features.Enabled(ctx, flags, features.IAM) }
}
