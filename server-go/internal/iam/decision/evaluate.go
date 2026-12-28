package decision

import (
	"context"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// ReasonGrantsUnavailable is a refusal because the caller's attachments could
// not be read or one of them could not be used.
const ReasonGrantsUnavailable Reason = "grants-unavailable"

// Decider runs a decision end to end: it resolves the resource from the
// database, reads the caller's attachments in the org that owns it, and decides.
type Decider struct {
	Directory Directory
	Grants    iam.GrantSource
	Cache     *iam.Cache
}

// Request is one request that reached a route.
type Request struct {
	Match  routepolicy.Match
	Method string
	Caller Caller
	// BodyOrgID is the org a project-creating request names in its body.
	BodyOrgID string
}

// Decide answers a request. It reads nothing for a caller whose credential the
// route table already settles (no credential, a service token), and a failed
// read is a deny.
func (d *Decider) Decide(ctx context.Context, req Request) Decision {
	in := Input{Row: req.Match.Row, Method: req.Method, Caller: req.Caller, OnOneself: req.Match.NamesOneself(req.Caller.UserID)}
	if !needsResource(in) {
		return Decide(in)
	}
	in.Resource = Resolve(ctx, d.Directory, req.Match, req.BodyOrgID)
	if in.Resource.Kind != KindOrg && in.Resource.Kind != KindProject {
		return Decide(in)
	}
	grants, err := iam.LoadGrants(ctx, d.Grants, d.Cache, in.Resource.OrgID, req.Caller.UserID)
	if err != nil {
		return deny(in, http.StatusServiceUnavailable, ReasonGrantsUnavailable)
	}
	in.Grants, in.GrantsOrgID = grants, in.Resource.OrgID
	return Decide(in)
}

// needsResource is whether the request can reach the step that uses the
// resource: a person's route that names a tenant.
func needsResource(in Input) bool {
	row, caller := in.Row, in.Caller
	if caller.Anonymous || caller.isCapabilityToken() || caller.UserID == "" || in.Method == http.MethodOptions {
		return false
	}
	if row.Auth != routepolicy.AuthSession && row.Auth != routepolicy.AuthHandlerSession {
		return false
	}
	return row.Param != routepolicy.ParamNone || row.BodyOrgRole != ""
}
