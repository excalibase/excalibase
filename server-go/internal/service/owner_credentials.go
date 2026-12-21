package service

import (
	"errors"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// ErrOwnerCredentialUnavailable is returned when a project's owner password
// cannot be read from, or kept in, the vault. The vault is its only home.
var ErrOwnerCredentialUnavailable = errors.New(domain.MsgTryAgain)

// OwnerPassword reads the owner password filed for the project in the vault.
func (s *ProvisioningService) OwnerPassword(projectID string) (string, error) {
	if s.vault == nil || s.vault.Sealed() {
		return "", withDetail(ErrOwnerCredentialUnavailable, "the vault is not available")
	}
	record, err := s.vault.Get(vaultCredentialPath(projectID, roleAdmin))
	if err != nil {
		return "", withDetail(ErrOwnerCredentialUnavailable, "%v", err)
	}
	if record["password"] == "" {
		return "", withDetail(ErrOwnerCredentialUnavailable, "no password is filed for project %s", projectID)
	}
	return record["password"], nil
}
