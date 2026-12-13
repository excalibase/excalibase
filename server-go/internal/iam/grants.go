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
	return grantsOf(ctx, source, cache, orgID, attachments)
}

// ServiceAccountGrantSource reads what is stored for a service account.
type ServiceAccountGrantSource interface {
	// ServiceAccountAttachments lists the account's attachments in the org. A disabled account, a deleted
	// one and one of another org have none.
	ServiceAccountAttachments(ctx context.Context, orgID, accountID string) ([]Attachment, error)
	PolicyDocument(ctx context.Context, orgID, policyID string, version int) ([]byte, error)
}

// LoadServiceAccountGrants is LoadGrants for a service account: all or nothing, read on every decision.
func LoadServiceAccountGrants(ctx context.Context, source ServiceAccountGrantSource, cache *Cache, orgID, accountID string) ([]Grant, error) {
	attachments, err := source.ServiceAccountAttachments(ctx, orgID, accountID)
	if err != nil {
		return nil, fmt.Errorf("read service account attachments: %w", err)
	}
	return grantsOf(ctx, source, cache, orgID, attachments)
}

// documentSource is what turning attachments into grants needs of the store.
type documentSource interface {
	PolicyDocument(ctx context.Context, orgID, policyID string, version int) ([]byte, error)
}

func grantsOf(ctx context.Context, source documentSource, cache *Cache, orgID string, attachments []Attachment) ([]Grant, error) {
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

func policyOf(ctx context.Context, source documentSource, cache *Cache, orgID string, attachment Attachment) (*Policy, error) {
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

// KeyPolicySource reads the custom policy an access key carries.
type KeyPolicySource interface {
	// KeyPolicy is the current version of the org's custom policy, as an org-wide attachment. A policy that is not
	// there is an error.
	KeyPolicy(ctx context.Context, orgID, policyID string) (Attachment, error)
	PolicyDocument(ctx context.Context, orgID, policyID string, version int) ([]byte, error)
}

// LoadKeyPolicy is the grant of a key's own policy. Like LoadGrants it is read on every decision, and a policy that
// cannot be read is an error, never a missing limit.
func LoadKeyPolicy(ctx context.Context, source KeyPolicySource, cache *Cache, orgID, policyID string) ([]Grant, error) {
	if source == nil || orgID == "" || policyID == "" {
		return nil, errUnusableAttachment
	}
	attachment, err := source.KeyPolicy(ctx, orgID, policyID)
	if err != nil {
		return nil, fmt.Errorf("read key policy: %w", err)
	}
	if attachment.CustomID != policyID || attachment.Managed != "" {
		return nil, errUnusableAttachment
	}
	return grantsOf(ctx, source, cache, orgID, []Attachment{attachment})
}
