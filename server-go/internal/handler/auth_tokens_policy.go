package handler

import (
	"context"
	"errors"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	errKeyPolicyManaged  = "a managed policy cannot be a key policy: copy it into a custom policy and use that"
	errKeyPolicyOff      = "key policies are not available on this platform"
	errKeyPolicyService  = "a service account token cannot carry a key policy"
	errKeyPolicyNarrowed = "a key narrowed by a policy may only mint, rotate or revoke keys with that same policy"
	errKeyPolicyUnread   = "key policies cannot be read right now"
	errPolicyNotFound    = "policy not found"
	errKeyPolicyProject  = "a key's project must be in the org of its policy"
)

// SetKeyPolicies wires the lookup of a key policy's org. Unset, every key policy is refused.
func (h *AuthHandler) SetKeyPolicies(resolver storage.KeyPolicyResolver) { h.keyPolicies = resolver }

// wantedKeyPolicy is the policy a new key is to carry: the one the body names or, for a caller key that carries a
// policy and names none, the caller's own, so a narrowed key never mints a full one.
func wantedKeyPolicy(caller *domain.AccessToken, named string) string {
	if named == "" && caller.HasKeyPolicy() {
		return caller.PolicyRef
	}
	return named
}

// keyPoliciesOn is whether a key policy would be honoured: it is an access key, and the policies decide requests.
func (h *AuthHandler) keyPoliciesOn(ctx context.Context) bool {
	return h.keyPolicies != nil && h.accessKeyStore() != nil &&
		features.Enabled(ctx, h.accessKeyFlags, features.AccessKeys) && features.Enabled(ctx, h.accessKeyFlags, features.IAMEnforce)
}

// resolveSubjectAndPolicy applies the service-principal rules, then the key policy rules.
func (h *AuthHandler) resolveSubjectAndPolicy(r *http.Request, user *domain.User, caller *domain.AccessToken, req createTokenRequest, spec *tokenSpec) *refusal {
	if refused := h.resolveTokenSubject(r, user, req, spec); refused != nil {
		return refused
	}
	return h.resolveKeyPolicy(r.Context(), user, caller, req, spec)
}

// resolveKeyPolicy sets the policy and its org on a new key. Only a custom policy of an org the user is in may be a
// key policy; any other id is answered like one that does not exist.
func (h *AuthHandler) resolveKeyPolicy(ctx context.Context, user *domain.User, caller *domain.AccessToken, req createTokenRequest, spec *tokenSpec) *refusal {
	policyID := wantedKeyPolicy(caller, req.PolicyID)
	if policyID == "" {
		return nil
	}
	if _, managed := iam.ManagedByID(policyID); managed {
		return &refusal{http.StatusBadRequest, errKeyPolicyManaged}
	}
	if req.UserID != "" || len(req.Permissions) > 0 {
		return &refusal{http.StatusBadRequest, errKeyPolicyService}
	}
	if !h.keyPoliciesOn(ctx) {
		return &refusal{http.StatusBadRequest, errKeyPolicyOff}
	}
	orgID, err := h.keyPolicies.KeyPolicyOrg(ctx, policyID, user.ID)
	switch {
	case errors.Is(err, storage.ErrPolicyNotFound), err == nil && caller.HasKeyPolicy() && orgID != caller.PolicyOrgID:
		return &refusal{http.StatusNotFound, errPolicyNotFound}
	case err != nil:
		return &refusal{http.StatusServiceUnavailable, errKeyPolicyUnread}
	}
	if req.ProjectID != "" && h.projectOrg(ctx, user, req.ProjectID) != orgID {
		return &refusal{http.StatusBadRequest, errKeyPolicyProject}
	}
	spec.policyRef, spec.policyOrgID = policyID, orgID
	return nil
}

// projectOrg is the org of a project the caller can reach, or "" for one they cannot or whose org is not known.
func (h *AuthHandler) projectOrg(ctx context.Context, user *domain.User, projectID string) string {
	if h.instanceStore == nil || h.orgStore == nil {
		return ""
	}
	access := custommw.ResolveProjectAccess(ctx, user, auth.GetToken(ctx), projectID, h.instanceStore, h.orgStore)
	switch {
	case access == nil:
		return ""
	case access.Instance != nil:
		return access.Instance.OrgID
	case access.Container != nil:
		return access.Container.OrgID
	}
	return ""
}

// restrictToCallerPolicy keeps a key with a policy to keys of that same policy: anything else it could mint, rotate
// or revoke is a key it does not contain.
func restrictToCallerPolicy(caller *domain.AccessToken, subjectPolicy string) *refusal {
	if caller.HasKeyPolicy() && subjectPolicy != caller.PolicyRef {
		return &refusal{http.StatusForbidden, errKeyPolicyNarrowed}
	}
	return nil
}

// keysOfCallerPolicy keeps, for a key that carries a policy, the keys of that same policy: the only ones it may
// rotate or revoke. Any other caller sees every token.
func keysOfCallerPolicy(caller *domain.AccessToken, tokens []*domain.AccessToken) []*domain.AccessToken {
	if !caller.HasKeyPolicy() {
		return tokens
	}
	kept := make([]*domain.AccessToken, 0, len(tokens))
	for _, t := range tokens {
		if t.PolicyRef == caller.PolicyRef {
			kept = append(kept, t)
		}
	}
	return kept
}
