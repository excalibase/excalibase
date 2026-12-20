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

const sshTunnelSwitchPattern = "/api/projects/{projectId}/ssh-tunnel/"

// sshTunnelRows are a project's SSH tunnel switch (EXC-966). A tunnel is an
// internet entry to the database, so turning it on sits on the admin rung, as
// opening the public port does.
var sshTunnelRows = []Row{
	{Methods: get, Pattern: sshTunnelSwitchPattern, Action: authz.DatabaseGetSSHTunnel, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Discloses: NoSecret, Note: "whether SSH tunnels to this database are on, whether they ignore its allow-list, and how to connect (the bastion's public address, its host key fingerprint and the target names); no customer key or person; 404 while sshbastion is off (EXC-966)", Database: true, MySQL: true},
	{Methods: put, Pattern: sshTunnelSwitchPattern, Action: authz.DatabaseSetSSHTunnel, Trust: trustExempt, TrustWhy: whyDatabasePort, Auth: AuthSession, SessionOnly: true, Unrestricted: true, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "turning SSH tunnels on, or letting them ignore the allow-list, is an admin decision; it opens a network path to the database, so a signed-in session only: no access token or key; both settings are named on every change; off by default; audited", Database: true, MySQL: true},
}

// sshBastionNote is what the bastion's calls share.
const sshBastionNote = "the SSH bastion's call, served on the in-cluster listener only, so the edge answers it as an unmounted route and a leaked token is no use from the internet; its token holds one capability per call, so a token that may recheck or report cannot open a tunnel; 404 while sshbastion is off (EXC-966)"

// sshBastionRows are the SSH bastion's calls (EXC-966). Each answers for one
// key's user from live state and judges no caller's own rights.
var sshBastionRows = []Row{
	{Methods: post, Pattern: "/internal/ssh/authorize", Trust: trustNone, Auth: AuthSession, Owner: OwnerNone, Capability: "sshbastion:authorize", ServiceOnly: true, Note: "decides one tunnel open for the key's user from live state and writes the opened session row before it answers; " + sshBastionNote},
	{Methods: post, Pattern: "/internal/ssh/recheck", Trust: trustNone, Auth: AuthSession, Owner: OwnerNone, Capability: "sshbastion:recheck", ServiceOnly: true, Note: "decides each live tunnel again from live state, key expiry included, and names the ones to close; " + sshBastionNote},
	{Methods: post, Pattern: "/internal/ssh/report", Trust: trustNone, Auth: AuthSession, Owner: OwnerNone, Capability: "sshbastion:report", ServiceOnly: true, Note: "records tunnel closes, byte counts and failed logins, the latter capped per minute; " + sshBastionNote},
	{Methods: get, Pattern: "/internal/ssh/events", Trust: trustNone, Auth: AuthSession, Owner: OwnerNone, Discloses: NoSecret, Capability: "sshbastion:recheck", ServiceOnly: true, Note: "the long-poll the bastion holds open: answers at once with the sessions a change just closed, or after at most 25 s with none; the same capability as the recheck, which is its floor; " + sshBastionNote},
	{Methods: get, Pattern: "/internal/ssh/keys", Trust: trustNone, Auth: AuthSession, Owner: OwnerNone, Discloses: NoSecret, Capability: "sshbastion:keys:read", ServiceOnly: true, Note: "the bastion's copy of the active keys: id, fingerprint, expiry and a revoked mark, never a user, name or key blob; ?after= is an xid8 watermark and an empty or unknown one gets a full snapshot; " + sshBastionNote},
	{Methods: get, Pattern: "/internal/ssh/denylist", Trust: trustNone, Auth: AuthSession, Owner: OwnerNone, Discloses: NoSecret, Capability: "sshbastion:denylist:read", ServiceOnly: true, Note: "the bastion's copy of the source addresses banned from its port after failed logins: address and expiry only, never a reason, note or count; ?after= is an xid8 watermark and an empty or unknown one gets a full snapshot; " + sshBastionNote},
}
