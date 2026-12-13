package enforce

import (
	"context"
	"errors"
	"sync"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/iam"
)

var errNoKeyPolicySource = errors.New("no store to read key policies from")

// keyPolicy is the policy an access key on the request carries (EXC-981), zero for any other credential.
type keyPolicy struct{ id, orgID string }

func keyPolicyOf(ctx context.Context) keyPolicy {
	token := auth.GetToken(ctx)
	if !token.HasKeyPolicy() {
		return keyPolicy{}
	}
	return keyPolicy{id: token.PolicyRef, orgID: token.PolicyOrgID}
}

func (k keyPolicy) applies() bool { return k.id != "" }

// outside is an org the key does not work in: every org but its policy's.
func (k keyPolicy) outside(orgID string) bool { return k.applies() && orgID != k.orgID }

// keyRead is the key's policy, read once per request.
type keyRead struct {
	once   sync.Once
	grants []iam.Grant
	err    error
}

// loadKey is the grant of the key's own policy for a decision in orgID: none for a credential without one, and
// none in an org the key does not work in, where the decision refuses it before any policy is asked.
func (q *requestReads) loadKey(ctx context.Context, orgID string) ([]iam.Grant, error) {
	if !q.key.applies() || q.key.outside(orgID) {
		return nil, nil
	}
	q.keyRead.once.Do(func() { q.keyRead.grants, q.keyRead.err = q.Gate.loadKeyPolicy(ctx, q.key) })
	return q.keyRead.grants, q.keyRead.err
}

func (g *Gate) loadKeyPolicy(ctx context.Context, key keyPolicy) ([]iam.Grant, error) {
	if g.keys == nil {
		return nil, errNoKeyPolicySource
	}
	grants, err := iam.LoadKeyPolicy(ctx, g.keys, g.cache, key.orgID, key.id)
	if err == nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return grants, err
}
