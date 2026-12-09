package decision

import (
	"context"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// ReasonServiceAccountRoute is a refusal because the route's row does not say a service account may call it.
const ReasonServiceAccountRoute Reason = "service-account-route"

// AccountDecider answers whether a service account may make a request: the same policies, the same deny-wins
// rule and the same resource names as for a person, over the grants of the account in the one org it belongs
// to. It is the only place that answers for an account; every handler behind it trusts that answer.
type AccountDecider struct {
	Directory Directory
	Grants    iam.ServiceAccountGrantSource
	Cache     *iam.Cache
}

// AccountRequest is one request that reached a route with a service account's key. OrgID is the org of the
// account, read from the key's own row.
type AccountRequest struct {
	Match     routepolicy.Match
	Method    string
	AccountID string
	OrgID     string
}

// accountCaller is what a service account's credential says about itself: it is no Studio session, and it is
// not narrowed by scopes; its policies are its only limit.
var accountCaller = Caller{NonSession: true}

// Decide answers a request. A row that does not say yes, an account with no org, an id that does not resolve,
// a resource of any other org, and any read that could not answer are each a deny, never an allow. A project
// of another org is answered as one that does not exist.
func (d *AccountDecider) Decide(ctx context.Context, req AccountRequest) Decision {
	in := Input{Row: req.Match.Row, Method: req.Method, Caller: accountCaller}
	switch {
	case !in.Row.ServiceAccount || req.AccountID == "" || req.OrgID == "":
		return deny(in, http.StatusForbidden, ReasonServiceAccountRoute)
	case d == nil || d.Directory == nil || d.Grants == nil:
		return deny(in, http.StatusServiceUnavailable, ReasonGrantsUnavailable)
	case in.Row.Param == routepolicy.ParamNone && in.Row.BodyOrgRole == "":
		return Decide(in)
	}
	in.Resource = Resolve(ctx, d.Directory, req.Match, "")
	if in.Resource.Kind != KindOrg && in.Resource.Kind != KindProject {
		return Decide(in)
	}
	if in.Resource.OrgID != req.OrgID {
		return deny(in, http.StatusNotFound, ReasonNotAMember)
	}
	grants, err := iam.LoadServiceAccountGrants(ctx, d.Grants, d.Cache, req.OrgID, req.AccountID)
	if err != nil {
		return deny(in, http.StatusServiceUnavailable, ReasonGrantsUnavailable)
	}
	in.Grants, in.GrantsOrgID = grants, req.OrgID
	return Decide(in)
}
