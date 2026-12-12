package auth

import (
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// ResourceSSHBastion is the resource of the SSH bastion's calls (EXC-966).
const ResourceSSHBastion = "sshbastion"

// ReservedForSSHBastion reports a capability only the bastion's own principal
// may hold: its calls, anything in its part of the vault, and the management
// of its tokens. A human credential never mints, widens or rotates onto one.
func ReservedForSSHBastion(c Capability) bool {
	switch c.Resource {
	case ResourceSSHBastion:
		return true
	case resourceVault:
		return c.Selector+pathSeparator == domain.SSHBastionSecretPrefix ||
			strings.HasPrefix(c.Selector, domain.SSHBastionSecretPrefix)
	case resourceServiceTokens:
		return c.Selector == domain.SSHBastionPrincipal
	}
	return false
}

// AnyReservedForSSHBastion reports whether a permission list names one.
// Entries that do not parse are left to the caller's own validation.
func AnyReservedForSSHBastion(permissions []string) bool {
	for _, raw := range permissions {
		parsed, err := ParseCapability(raw)
		if err == nil && ReservedForSSHBastion(parsed) {
			return true
		}
	}
	return false
}

// IsSSHBastionPrincipal reports the bastion's own service principal.
func IsSSHBastionPrincipal(user *domain.User) bool {
	return user != nil && user.IsService() && user.Username == domain.SSHBastionPrincipal
}

// MayExercise reports whether user may use the granted want: a bastion
// capability counts only on the bastion's principal.
func MayExercise(user *domain.User, want Capability) bool {
	return !ReservedForSSHBastion(want) || IsSSHBastionPrincipal(user)
}
