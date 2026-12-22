package service

import (
	"context"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/tenantcert"
)

const (
	readRoleCredentialFailed = "read %s credential: %w"
	fileRoleCredentialFailed = "file %s credential: %w"
)

// signsInByCertificate reports whether the platform's roles reach this database by client certificate: a database
// on Kubernetes. A single host's serves no TLS.
func (s *ProvisioningService) signsInByCertificate(inst *domain.DatabaseInstance) bool {
	return s.k8sClient != nil && s.dockerClient == nil && inst.DeploymentMode != domain.ModeDocker
}

// fileRoleLogin files a platform role's login, with its client certificate on Kubernetes. The caller has given the
// role that password in the database.
func (s *ProvisioningService) fileRoleLogin(ctx context.Context, spec projectRoleSpec, role, password string) error {
	record := specCredentialRecord(spec, role, password)
	if s.k8sClient != nil && s.dockerClient == nil {
		ca, err := readClusterCA(ctx, s.k8sClient, spec.namespace, spec.projectID)
		if err != nil {
			return err
		}
		material, err := tenantcert.Issue(ca, role, time.Now())
		if err != nil {
			return fmt.Errorf("issue %s certificate: %w", role, err)
		}
		record = material.AddTo(record)
	}
	if err := s.vault.Put(vaultCredentialPath(spec.projectID, role), record); err != nil {
		return fmt.Errorf(fileRoleCredentialFailed, role, err)
	}
	return nil
}

// issuePromotedCertificateLogins gives the promoted database a login of its own for each platform role its source
// files. Its pg_hba admits those roles by certificate only, signed by its own cluster's CA, however the source
// signs them in. A login already filed for that CA is left alone, so a promotion can be finished by asking again.
func (s *ProvisioningService) issuePromotedCertificateLogins(ctx context.Context, promoted, source *domain.DatabaseInstance,
	sourceFiled, filed map[string]bool) error {

	ca, err := readClusterCA(ctx, s.k8sClient, promoted.Namespace, promoted.ProjectID)
	if err != nil {
		return err
	}
	spec := reconcileSpec(promoted)
	for _, role := range tenantcert.PlatformRoles {
		if !sourceFiled[vaultCredentialPath(source.ProjectID, role)] {
			continue
		}
		current, err := s.holdsCurrentCertificate(promoted.ProjectID, role, string(ca.CertPEM), filed)
		if err != nil {
			return err
		}
		if current {
			continue
		}
		if err := s.replaceRoleLogin(ctx, promoted, spec, role); err != nil {
			return err
		}
	}
	return nil
}

// holdsCurrentCertificate reports whether the project already files a login for role that this CA signed and that
// is not due for renewal.
func (s *ProvisioningService) holdsCurrentCertificate(projectID, role, rootCert string, filed map[string]bool) (bool, error) {
	path := vaultCredentialPath(projectID, role)
	if !filed[path] {
		return false, nil
	}
	record, err := s.vault.Get(path)
	if err != nil {
		return false, fmt.Errorf(readRoleCredentialFailed, role, err)
	}
	return !tenantcert.RenewalDue(record, rootCert, time.Now()), nil
}

// replaceRoleLogin gives role a new password in the database, so none it carried still works, and files its login.
func (s *ProvisioningService) replaceRoleLogin(ctx context.Context, inst *domain.DatabaseInstance, spec projectRoleSpec, role string) error {
	password := generatePassword(32)
	verifiers, err := roleVerifiers([]RolePassword{{Role: role, Password: password}})
	if err != nil {
		return err
	}
	if err := s.execAsSuperuser(ctx, inst, "", BuildProjectRoleResetSQL(verifiers)); err != nil {
		return fmt.Errorf("replace the password the %s login carried: %w", role, err)
	}
	return s.fileRoleLogin(ctx, spec, role, password)
}

// missingPlatformLogins lists the platform logins vault should hold for the project and does not: on Kubernetes
// every role that signs in by certificate, elsewhere the scheduler's, which a project registered before EXC-623 lacks.
func (s *ProvisioningService) missingPlatformLogins(inst *domain.DatabaseInstance) ([]string, error) {
	filed, err := s.filedCredentialPaths(inst.ProjectID)
	if err != nil {
		return nil, err
	}
	roles := []string{roleScheduler}
	if s.signsInByCertificate(inst) {
		roles = tenantcert.PlatformRoles
	}
	var missing []string
	for _, role := range roles {
		if !filed[vaultCredentialPath(inst.ProjectID, role)] {
			missing = append(missing, role)
		}
	}
	return missing, nil
}
