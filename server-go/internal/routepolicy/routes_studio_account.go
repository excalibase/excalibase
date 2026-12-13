package routepolicy

import "github.com/excalibase/provisioning-poc/internal/authz"

const emailChangePattern = "/api/auth/email-change"

// studioAccountRows are a Studio account's own password and address (EXC-988).
// A stolen session alone must not change either, so each change asks for the
// password again and, when on, the second step; a signed-in session only.
var studioAccountRows = []Row{
	{Methods: post, Pattern: "/api/auth/password", Action: authz.SelfChangePassword, Trust: trustNone, Auth: AuthSession, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Note: "the current password again (and the second step when on), checked after the new one is valid so a typo spends no code; ends every session, then starts a fresh one for this browser; access keys go only when asked; 10 an hour per account; audited and mailed; an account with no password is sent to the reset link (409)"},
	{Methods: get, Pattern: emailChangePattern, Action: authz.SelfChangeEmail, Auth: AuthSession, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Discloses: NoSecret, Note: "the caller's own open change of address (the new address and when its link expires), never the link; the same whether the asked-for address is free or taken"},
	{Methods: post, Pattern: emailChangePattern, Action: authz.SelfChangeEmail, Trust: trustNone, Auth: AuthSession, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Note: "the password again (and the second step when on); the new address must pass the sign-up address rules; one uniform 202 whether or not another account holds it, and only that mailbox is told; refused while an earlier change can still be undone; 10 an hour per account; audited; 503 without outgoing mail"},
	{Methods: get, Pattern: emailChangePattern + "/undone", Action: authz.SelfChangeEmail, Auth: AuthSession, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Discloses: NoSecret, Note: "the access changes the caller's own last undo, within 30 days, listed instead of rolling back: kind, org, the person, policy or service account, and when; changes the account itself made, so nothing another account did"},
	{Methods: del, Pattern: emailChangePattern, Action: authz.SelfChangeEmail, Trust: trustNone, Auth: AuthSession, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Note: "drops the caller's own unconfirmed change, so its link stops working"},
	{Methods: post, Pattern: emailChangePattern + "/confirm", Action: authz.SelfChangeEmail, Trust: trustNone, Auth: AuthSession, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Note: "the token from the link mailed to the new address, spent only by the signed-in account that asked, once, within an hour; any other caller gets the uniform 400 and leaves it unspent; ends every other session and rotates this one; mails the old address an undo link; audited"},
	{Methods: post, Pattern: emailChangePattern + "/revert", Trust: trustNone, Auth: AuthPublic, Note: "the token from the undo link mailed to the old address is the credential: once, within 72 hours, while the account still holds the address the change set; moves the account back, unlinks provider sign-ins made on the new address, revokes every SSH key, removes members the account added and a two-step sign-in set up since the request less a session lifetime, ends every session and access key and leaves a password nobody knows; other access changes are listed, not rolled back; rate-limited per IP; audited"},
}
