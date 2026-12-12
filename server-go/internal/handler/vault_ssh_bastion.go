package handler

import (
	"net/http"
	"slices"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

const capVaultReadPrefix = "vault:read:"

// isSSHBastionSecret reports a path in the SSH bastion's part of the vault (EXC-966).
func isSSHBastionSecret(path string) bool {
	return strings.HasPrefix(strings.TrimLeft(path, "/"), domain.SSHBastionSecretPrefix)
}

// coversSSHBastionHostKey reports whether a delete of every secret under prefix
// would remove the host key.
func coversSSHBastionHostKey(prefix string) bool {
	return strings.HasPrefix(domain.SSHBastionHostKeyPath, strings.TrimLeft(prefix, "/"))
}

// refuseSSHBastionSecretRead answers 404 unless the caller's token is granted
// exactly this secret and held by the bastion's own principal: not a wildcard,
// not a human of any role, not a grant that reached another account. The answer is
// the same as for a missing secret.
func refuseSSHBastionSecretRead(w http.ResponseWriter, r *http.Request, path string) bool {
	if !isSSHBastionSecret(path) {
		return false
	}
	token := auth.GetToken(r.Context())
	if token != nil && auth.IsSSHBastionPrincipal(auth.GetUser(r.Context())) && slices.Contains(token.Permissions, capVaultReadPrefix+strings.TrimLeft(path, "/")) {
		return false
	}
	httpError(w, errSecretNotFound, http.StatusNotFound)
	return true
}

// refuseSSHBastionHostKeyChange answers 403 when the request would replace or
// remove the host key: a new key shows every customer a changed-key warning,
// so it is only ever created by the control plane, never through these routes.
func refuseSSHBastionHostKeyChange(w http.ResponseWriter, touches bool) bool {
	if touches {
		httpError(w, "the SSH bastion host key is not changed through the secret routes", http.StatusForbidden)
	}
	return touches
}
