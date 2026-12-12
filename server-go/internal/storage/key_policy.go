package storage

import (
	"context"
	"errors"
	"strings"
)

// ErrPolicyUsedByKeys refuses to delete a policy that active access keys carry. The database would delete those
// keys with the policy; the refusal is for the person, so they see which keys would stop working.
var ErrPolicyUsedByKeys = errors.New("active access keys use this policy: revoke them first")

// PolicyKeysError is ErrPolicyUsedByKeys with the public IDs of the keys.
type PolicyKeysError struct{ KeyIDs []string }

func (e *PolicyKeysError) Error() string {
	return ErrPolicyUsedByKeys.Error() + ": " + strings.Join(e.KeyIDs, ", ")
}

func (e *PolicyKeysError) Is(target error) bool { return target == ErrPolicyUsedByKeys }

// KeyPolicyResolver finds the org of the custom policy a new access key is to carry.
type KeyPolicyResolver interface {
	// KeyPolicyOrg is the org of a custom policy when the user holds an attachment in that org.
	// An unknown policy, a managed one and one of an org the user is not in are all ErrPolicyNotFound.
	KeyPolicyOrg(ctx context.Context, policyID, userID string) (string, error)
}
