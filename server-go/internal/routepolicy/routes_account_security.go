package routepolicy

import "github.com/excalibase/provisioning-poc/internal/authz"

// accountSecurityRows are the caller's own browser sessions and recovery codes (EXC-990). Signed-in
// session only: a leaked access token must not see or end its owner's sessions or mint recovery codes.
var accountSecurityRows = []Row{
	{Methods: get, Pattern: "/api/auth/sessions/", Action: authz.SelfListSessions, Auth: AuthSession, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Discloses: NoSecret, Note: "lists the caller's own live browser sessions: a random id, how it signed in, a /24 or /48 network, a browser-and-system label, when it started and was last used, and which one is the caller's; never the token or its hash; a signed-in session only (EXC-990)"},
	{Methods: del, Pattern: "/api/auth/sessions/{sessionId}", Action: authz.SelfRevokeSession, Trust: trustNone, Auth: AuthSession, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Note: "ends one of the caller's other sessions, scoped to the caller inside the statement so another account's id is a 404; the caller's own session is a 409 (sign out instead); audited; a signed-in session only"},
	{Methods: post, Pattern: "/api/auth/sessions/revoke-others", Action: authz.SelfRevokeSession, Trust: trustNone, Auth: AuthSession, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Note: "ends every session of the caller but the one making the call; access keys stay; audited; a signed-in session only"},
	{Methods: post, Pattern: "/api/auth/mfa/recovery-codes", Action: authz.SelfManageMFA, Trust: trustNone, Auth: AuthSession, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Note: "the password plus a code from the app (a recovery code is refused) replace every recovery code; the new ones are shown once; guesses count toward the second step's lock; audited; a signed-in session only (EXC-990)"},
}
