package sshhostkey

import (
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// Read returns the stored host key's public half and never creates one: a
// request that only shows the fingerprint must not decide what the key is.
func Read(secrets Secrets) (HostKey, error) {
	stored, err := secrets.Get(domain.SSHBastionHostKeyPath)
	if err != nil {
		return HostKey{}, fmt.Errorf("ssh bastion host key: read: %w", err)
	}
	return parseStored(stored)
}
