package routepolicy

import "github.com/excalibase/provisioning-poc/internal/authz"

// trustRows are how a limited account reads its trust and verifies (EXC-899). Signed-in session only,
// and the start is never refused for trust: it is how an account leaves the limited state.
var trustRows = []Row{
	{Methods: get, Pattern: "/api/trust/", Action: authz.SelfGetTrust, Auth: AuthSession, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Discloses: NoSecret, Note: "the caller's own trust state, the policy and the counts of the last check, never the GitHub account's id; not mounted while the limited trial is off"},
	{Methods: post, Pattern: "/api/trust/github/start", Action: authz.SelfStartTrustVerify, Trust: trustNone, Auth: AuthSession, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Note: "starts the caller's own GitHub verification; rate-limited; not mounted while the limited trial is off"},
}
