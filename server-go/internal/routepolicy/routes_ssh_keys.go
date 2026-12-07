package routepolicy

import "github.com/excalibase/provisioning-poc/internal/authz"

// sshKeyRows are the caller's own SSH bastion keys (EXC-966). A key is a
// credential the account holder manages by hand, so a signed-in session only.
var sshKeyRows = []Row{
	{Methods: get, Pattern: "/api/auth/ssh-keys/", Action: authz.SelfListSSHKeys, Auth: AuthSession, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Discloses: NoSecret, Note: "lists the caller's own SSH keys (fingerprint, name, expiry, last use), never key material; a signed-in session only; 404 while sshbastion is off (EXC-966)"},
	{Methods: del, Pattern: "/api/auth/ssh-keys/{keyId}", Action: authz.SelfRevokeSSHKey, Trust: trustNone, Auth: AuthSession, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Note: "revokes the caller's own key, scoped to the caller inside the statement so another user's id is a 404; audited; a signed-in session only"},
}
