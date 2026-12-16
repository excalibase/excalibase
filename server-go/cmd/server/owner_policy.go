package main

import (
	"github.com/excalibase/provisioning-poc/internal/iam/membership"
)

// ownerPolicyOf makes an "owners" mail follow the owner-level managed policy . A store
// that cannot list them leaves the mail with nobody to send to, never to the owner rows.
func ownerPolicyOf(store any) *membership.OwnerPolicy {
	owners, _ := store.(membership.PolicyOwnerLister)
	return &membership.OwnerPolicy{Owners: owners}
}
