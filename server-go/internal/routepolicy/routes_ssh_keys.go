package routepolicy

import "github.com/excalibase/provisioning-poc/internal/authz"

// sshKeyRows are the caller's own SSH bastion keys (EXC-966). A key is a
// credential the account holder manages by hand, so a signed-in session only.
var sshKeyRows = []Row{
	{Methods: get, Pattern: "/api/auth/ssh-keys/", Action: authz.SelfListSSHKeys, Auth: AuthSession, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Discloses: NoSecret, Note: "lists the caller's own SSH keys (fingerprint, name, expiry, last use), never key material; a signed-in session only; 404 while sshbastion is off (EXC-966)"},
	{Methods: post, Pattern: "/api/auth/ssh-keys/challenge", Action: authz.SelfChallengeSSHKey, Trust: trustNone, Auth: AuthSession, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Discloses: NoSecret, Note: "issues the one-time text the caller signs to prove they hold the key they are adding; issued whatever the key's state, so it says nothing about a key; 5 an hour per account; a signed-in session only"},
	{Methods: post, Pattern: "/api/auth/ssh-keys/", Action: authz.SelfAddSSHKey, Trust: trustNone, Auth: AuthSession, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Discloses: NoSecret, Note: "adds the caller's key: the password again (and the second step when on), then the signed challenge, which is spent on the first attempt; every refusal about the key is one uniform 400; audited and mailed; a signed-in session only"},
	{Methods: post, Pattern: "/api/auth/ssh-keys/confirm", Action: authz.SelfConfirmSSHKey, Trust: trustNone, Auth: AuthSession, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Discloses: NoSecret, Note: "activates the key an account with no password proved, with the token from the link mailed to that account; the token works once, for 30 minutes, for the signed-in account only; every refusal is the uniform 400; audited and mailed; a signed-in session only"},
	{Methods: del, Pattern: "/api/auth/ssh-keys/{keyId}", Action: authz.SelfRevokeSSHKey, Trust: trustNone, Auth: AuthSession, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Note: "revokes the caller's own key, scoped to the caller inside the statement so another user's id is a 404; audited; a signed-in session only"},
}
