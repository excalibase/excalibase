package routepolicy

import "github.com/excalibase/provisioning-poc/internal/authz"

// accountDeleteNote is what every account-deletion route shares.
const accountDeleteNote = "404 while accountdelete is off (EXC-989)"

// accountDeleteRows are a Studio account's own deletion (EXC-989). It ends every
// credential the account holds, so a signed-in session only, never a token or key.
var accountDeleteRows = []Row{
	{Methods: get, Pattern: "/api/auth/account/deletion-preview", Action: authz.SelfDeleteAccount, Auth: AuthSession, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Discloses: NoSecret, Note: "what the caller's own deletion would remove (orgs owned alone, their projects, the keys the caller made) and what blocks it; never key material; scoped to the caller in the store; " + accountDeleteNote},
	{Methods: post, Pattern: "/api/auth/account/delete", Action: authz.SelfDeleteAccount, Trust: trustNone, Auth: AuthSession, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Note: "deletes the caller's own account: the address typed out, then the password again and the second step when on; switches the account off and revokes every credential at once, purges after a 7-day grace; refused while suspended or while the caller is the accountable owner of an org with other members; audited and mailed with a cancel link; " + accountDeleteNote},
	{Methods: post, Pattern: "/api/auth/account/delete/confirm", Action: authz.SelfDeleteAccount, Trust: trustNone, Auth: AuthSession, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Note: "records the deletion of an account with no password with the token mailed to it; the token works once, for 30 minutes, for the signed-in account only; rate-limited; " + accountDeleteNote},
	{Methods: post, Pattern: "/api/auth/account/delete/cancel", Trust: trustNone, Auth: AuthPublic, Note: "the mailed cancel token is the credential: the account is switched off, so no session exists; works once, until the deletion is due, never for a suspended account; credentials stay revoked; rate-limited per address; " + accountDeleteNote},
}
