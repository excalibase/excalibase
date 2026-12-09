package main

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam/membership"
)

// policiesDecide reports whether FEATURE_IAMENFORCE is on, for work that runs with no request to say so.
func policiesDecide(cfg config.AppConfig) func(context.Context) bool {
	return func(ctx context.Context) bool { return features.Enabled(ctx, cfg.Features(), features.IAMEnforce) }
}

// ownerPolicyOf makes an "owners" mail follow the owner-level managed policy while the policies decide. A store
// that cannot list them leaves the mail with nobody to send to while the flag is on, never to the owner rows.
func ownerPolicyOf(cfg config.AppConfig, store any) *membership.OwnerPolicy {
	owners, _ := store.(membership.PolicyOwnerLister)
	return &membership.OwnerPolicy{Enforcing: policiesDecide(cfg), Owners: owners}
}
