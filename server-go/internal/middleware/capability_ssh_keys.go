package middleware

import "github.com/excalibase/provisioning-poc/internal/auth"

// sshKeysRoute and sshDenyListRoute are the SSH bastion's pulls of the active
// keys and of the banned source addresses (EXC-966).
const (
	sshKeysRoute     = "/internal/ssh/keys"
	sshDenyListRoute = "/internal/ssh/denylist"
)

const (
	capActionKeys     = "keys"
	capActionDenyList = "denylist"
)

// SSHBastionKeysReadCapability is what GET /internal/ssh/keys demands: the
// bastion's own grant to read the key list, which opens no other call.
func SSHBastionKeysReadCapability() auth.Capability {
	return auth.Capability{Resource: capResourceSSHBastion, Action: capActionKeys, Selector: capActionRead}
}

// SSHBastionDenyListReadCapability is what GET /internal/ssh/denylist demands:
// the bastion's own grant to read the address bans, which opens no other call.
func SSHBastionDenyListReadCapability() auth.Capability {
	return auth.Capability{Resource: capResourceSSHBastion, Action: capActionDenyList, Selector: capActionRead}
}
