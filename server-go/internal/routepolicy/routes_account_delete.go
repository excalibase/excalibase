package routepolicy

import "github.com/excalibase/provisioning-poc/internal/authz"

// accountDeleteNote is what every account-deletion route shares.
const accountDeleteNote = "404 while accountdelete is off (EXC-989)"

// accountDeleteRows are a Studio account's own deletion (EXC-989). It ends every
// credential the account holds, so a signed-in session only, never a token or key.
var accountDeleteRows = []Row{
	{Methods: get, Pattern: "/api/auth/account/deletion-preview", Action: authz.SelfDeleteAccount, Auth: AuthSession, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Discloses: NoSecret, Note: "what the caller's own deletion would remove (orgs owned alone, their projects, the keys the caller made) and what blocks it; never key material; scoped to the caller in the store; " + accountDeleteNote},
	{Methods: post, Pattern: "/api/auth/account/delete", Action: authz.SelfDeleteAccount, Trust: trustNone, Auth: AuthSession, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Note: "deletes the caller's own account: the address typed out, then the password again and the second step when on; switches the account off and revokes every credential at once, purges after a 7-day grace, or at once when deleteNow is set (the typed words \"delete now\" are checked before the password; no cancel link is mailed then); refused while suspended or while the caller is the accountable owner of an org with other members; audited and mailed with a cancel link; " + accountDeleteNote},
	{Methods: post, Pattern: "/api/auth/account/delete/confirm", Action: authz.SelfDeleteAccount, Trust: trustNone, Auth: AuthSession, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Note: "records the deletion of an account with no password with the token mailed to it; the token works once, for 30 minutes, for the signed-in account only; rate-limited; " + accountDeleteNote},
	{Methods: post, Pattern: "/api/auth/account/delete/cancel", Trust: trustNone, Auth: AuthPublic, Note: "the mailed cancel token is the credential: the account is switched off, so no session exists; works once, until the deletion is due, never for a suspended account; credentials stay revoked; rate-limited per address; " + accountDeleteNote},
	{Methods: get, Pattern: "/api/admin/attention/stuck-account-deletions", Auth: AuthSession, Action: authz.PlatformReadConsole, SessionOnly: true, Permission: permManageOrgs, Owner: OwnerPlatformRole, Unrestricted: true, Discloses: NoSecret, Note: "needs-attention card (EXC-1127): account deletions more than a day past due, with the holder's address and what blocks each (project, container or shared org, with the platform's own reason); paged by cursor; platform_admin session only; not mounted where the deletion is not wired"},
	{Methods: post, Pattern: "/api/auth/account/delete/now", Trust: trustNone, Auth: AuthPublic, Note: "delete now during the 7 days (EXC-1111c): the mailed cancel token is the credential and names the account, whose password and second step are checked again; an account with no password gets a second mailed link instead, which works once for 30 minutes; the typed words are checked first; works once, until the deletion is due, never for a suspended account; answers a wrong token as the cancel does; rate-limited per address, body-limited; " + accountDeleteNote},
}
