package iam

import (
	"context"
	"errors"
	"fmt"
)

// Attachment is one stored attachment of a principal in an org, as the store
// holds it: a managed policy by name, or a custom policy by id and version,
// with the scope it applies in. DenyBearing is the flag stored when the custom
// policy was created.
type Attachment struct {
	Managed     string
	CustomID    string
	Version     int
	DenyBearing bool
	Scope       string
}

// GrantSource reads what is stored. It is asked on every decision, so a detach
// or a policy edit applies to the next request on every replica.
type GrantSource interface {
	// Attachments lists the principal's attachments in the org; none is an empty list.
	Attachments(ctx context.Context, orgID, userID string) ([]Attachment, error)
	// PolicyDocument is the stored document of exactly that version of an org's
	// policy. A version that is no longer current is an error, not the newer one.
	PolicyDocument(ctx context.Context, orgID, policyID string, version int) ([]byte, error)
}

var errUnusableAttachment = errors.New("attachment names no policy, or two")

// LoadGrants turns the principal's stored attachments into grants. It is
// all or nothing: an attachment that cannot be used (an unknown managed policy,
// a missing version, a document that no longer parses) is an error, never a
// shorter list, because a missing deny would widen access.
func LoadGrants(ctx context.Context, source GrantSource, cache *Cache, orgID, userID string) ([]Grant, error) {
	attachments, err := source.Attachments(ctx, orgID, userID)
	if err != nil {
		return nil, fmt.Errorf("read attachments: %w", err)
	}
	grants := make([]Grant, 0, len(attachments))
	for _, attachment := range attachments {
		policy, err := policyOf(ctx, source, cache, orgID, attachment)
		if err != nil {
			return nil, err
		}
		grants = append(grants, Grant{Policy: policy, Scope: attachment.Scope})
	}
	return grants, nil
}

func policyOf(ctx context.Context, source GrantSource, cache *Cache, orgID string, attachment Attachment) (*Policy, error) {
	if (attachment.Managed == "") == (attachment.CustomID == "") {
		return nil, errUnusableAttachment
	}
	if attachment.Managed != "" {
		return managedByID(attachment.Managed)
	}
	load := func() ([]byte, error) {
		return source.PolicyDocument(ctx, orgID, attachment.CustomID, attachment.Version)
	}
	return cache.Get(orgID, attachment.CustomID, attachment.Version, attachment.DenyBearing, load)
}

func managedByID(id string) (*Policy, error) {
	for _, policy := range ManagedPolicies() {
		if policy.ID() == id {
			return policy, nil
		}
	}
	return nil, fmt.Errorf("managed policy %s does not exist", quote(id))
}
