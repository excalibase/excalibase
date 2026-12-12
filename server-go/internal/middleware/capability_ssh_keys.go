package middleware

import "github.com/excalibase/provisioning-poc/internal/auth"

// sshKeysRoute is the SSH bastion's pull of the active keys (EXC-966).
const sshKeysRoute = "/internal/ssh/keys"

const capActionKeys = "keys"

// SSHBastionKeysReadCapability is what GET /internal/ssh/keys demands: the
// bastion's own grant to read the key list, which opens no other call.
func SSHBastionKeysReadCapability() auth.Capability {
	return auth.Capability{Resource: capResourceSSHBastion, Action: capActionKeys, Selector: capActionRead}
}
