package auth

import "context"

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
func WithServiceAccountPrincipal(ctx context.Context, id ServiceAccountIdentity) context.Context {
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
