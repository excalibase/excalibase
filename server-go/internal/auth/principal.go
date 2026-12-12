package auth

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// PrincipalKind says what kind of caller a request carries.
type PrincipalKind string

const (
	PrincipalUser           PrincipalKind = "user"
	PrincipalServiceAccount PrincipalKind = "service_account"
)

// Principal is who a request acts as. A service account is never a user: the context holds no *domain.User for
// it, and nothing here invents one.
type Principal struct {
	Kind  PrincipalKind
	ID    string
	OrgID string
}

const principalKey contextKey = "auth_principal"

// WithServiceAccountPrincipal returns ctx carrying a service account as the caller.
// What the account makes in the request is tied to the key it signed in with.
func WithServiceAccountPrincipal(ctx context.Context, id ServiceAccountIdentity) context.Context {
	ctx = credgen.WithServiceKey(ctx, domain.ServiceAccountActor(id.AccountID), id.KeyID)
	return context.WithValue(ctx, principalKey, Principal{Kind: PrincipalServiceAccount, ID: id.AccountID, OrgID: id.OrgID})
}

// WithoutServiceAccountPrincipal returns ctx as an anonymous caller would have it.
func WithoutServiceAccountPrincipal(ctx context.Context) context.Context {
	return context.WithValue(ctx, principalKey, Principal{})
}

// GetServiceAccountPrincipal returns the service account the request acts as.
func GetServiceAccountPrincipal(ctx context.Context) (Principal, bool) {
	principal, _ := ctx.Value(principalKey).(Principal)
	return principal, principal.Kind == PrincipalServiceAccount
}

// GetPrincipal returns who the request acts as: a service account, or the signed-in user.
func GetPrincipal(ctx context.Context) (Principal, bool) {
	if principal, ok := GetServiceAccountPrincipal(ctx); ok {
		return principal, true
	}
	if user := GetUser(ctx); user != nil {
		return Principal{Kind: PrincipalUser, ID: user.ID}, true
	}
	return Principal{}, false
}

const permitKey contextKey = "auth_service_account_permit"

// ServiceAccountPermit is the answer of the policy decision that allowed this request for a service account:
// who, in which org, and what the path named once it was resolved. Only the gate that decides sets it. A gate
// below it never asks the account for a role; it asks whether this permit covers the project it resolved.
type ServiceAccountPermit struct {
	AccountID string
	OrgID     string
	// ProjectID is the project container the path resolved to; empty on a route that names none.
	ProjectID string
	// TargetID is the id the path resolved to: the container's prj- id, or the internal key of the database
	// the path named. A gate compares it with what it resolves from the path itself.
	TargetID string
	// Action is what the route asks for.
	Action string
}

// WithServiceAccountPermit returns ctx carrying the decision that allowed the request.
func WithServiceAccountPermit(ctx context.Context, permit ServiceAccountPermit) context.Context {
	return context.WithValue(ctx, permitKey, permit)
}

// ServiceAccountPermitOf returns the permit the request holds. A permit counts only for the account and org
// the request's principal is: one that was given to any other, or a request that carries no service account,
// holds none.
func ServiceAccountPermitOf(ctx context.Context) (ServiceAccountPermit, bool) {
	principal, ok := GetServiceAccountPrincipal(ctx)
	permit, held := ctx.Value(permitKey).(ServiceAccountPermit)
	if !ok || !held || permit.AccountID != principal.ID || permit.OrgID != principal.OrgID || permit.OrgID == "" {
		return ServiceAccountPermit{}, false
	}
	return permit, true
}
