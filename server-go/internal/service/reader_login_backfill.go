package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// OperationReaderLogin claims a project while its read-only login is created.
const OperationReaderLogin ProjectOperation = "read-only login creation"

var (
	// ErrReaderLoginExists: the project already has the login; its password is reset, not shown again.
	ErrReaderLoginExists = errors.New("the project already has a read-only login")
	// ErrReaderLoginOff: read-only logins are not switched on.
	ErrReaderLoginOff = errors.New("read-only logins are not available")
	// ErrReaderLoginRolesPending: the platform's own roles are still being brought up to date.
	ErrReaderLoginRolesPending = errors.New("the project's platform roles are being brought up to date; try again shortly")
)

// readLoginSwitchedOn is whether adding a read-only login to an older project is on: choosing copies and read-only logins, with a vault to file it in.
func (s *ProvisioningService) readLoginSwitchedOn(ctx context.Context) bool {
	return features.Enabled(ctx, s.flags, features.DBHA) && features.Enabled(ctx, s.flags, features.DBReadRole) && s.vault != nil
}

// readLoginOffered is whether Studio should offer adding the login: it is on and the project has none filed.
func (s *ProvisioningService) readLoginOffered(ctx context.Context, projectID string) bool {
	if !s.readLoginSwitchedOn(ctx) {
		return false
	}
	filed, err := s.HasReaderLogin(projectID)
	return err == nil && !filed
}

// ReaderLogin is the login a project gets once, with the password shown now.
type ReaderLogin struct {
	Username string
	Password string
}

// CreateReaderLogin gives a running project that was made before the
// read-only login existed one: the role, its pg_hba line on a cluster
// that predates it, and the password in vault (EXC-955). The password comes
// back now; asking again is ErrReaderLoginExists.
func (s *ProvisioningService) CreateReaderLogin(ctx context.Context, projectID string) (*ReaderLogin, error) {
	if !s.readLoginSwitchedOn(ctx) {
		return nil, ErrReaderLoginOff
	}
	inst, release, err := s.holdProject(ctx, projectID, OperationReaderLogin, requireActive)
	if err != nil {
		return nil, err
	}
	defer release()
	filed, err := s.HasReaderLogin(projectID)
	if err != nil {
		return nil, err
	}
	if filed {
		return nil, ErrReaderLoginExists
	}
	password := generatePassword(32)
	if inst.DBType == domain.MySQL {
		err = s.createMySQLReader(ctx, inst, password)
	} else {
		err = s.createPostgresReader(ctx, inst, password)
	}
	if err != nil {
		return nil, err
	}
	return &ReaderLogin{Username: roleReader, Password: password}, nil
}

func (s *ProvisioningService) createPostgresReader(ctx context.Context, inst *domain.DatabaseInstance, password string) error {
	if err := inst.Infra.Validate(); err != nil {
		return fmt.Errorf("create the read-only login of %s: %w", inst.ProjectID, err)
	}
	spec := reconcileSpec(inst)
	creds, schedulerMissing, err := s.filedRoleCredentials(inst.ProjectID)
	if err != nil {
		return err
	}
	if schedulerMissing {
		return ErrReaderLoginRolesPending
	}
	creds.readerPassword = password
	roleSQL, err := projectRoleSQL(spec, creds, s.publicationName)
	if err != nil {
		return err
	}
	verifiers, err := roleVerifiers([]RolePassword{{Role: roleReader, Password: password}})
	if err != nil {
		return err
	}
	roleSQL += BuildProjectRoleResetSQL(verifiers)
	if err := s.ensureReaderHBA(ctx, inst); err != nil {
		return err
	}
	exec := s.roleSQLExecer(spec.namespace, inst.Infra.PostgresPrimaryPod())
	if err := runSuperuserRoleSQL(ctx, exec, spec.databaseName, registrationScripts(roleSQL, "")...); err != nil {
		return fmt.Errorf("create the read-only login: %w", err)
	}
	if err := s.vault.Put(vaultCredentialPath(inst.ProjectID, roleReader), specCredentialRecord(spec, roleReader, password)); err != nil {
		return fmt.Errorf("file the read-only login: %w", err)
	}
	return nil
}

// ensureReaderHBA lets the cluster admit the reader; a single host has no cluster to change,
// and its image's catch-all line already lets the reader in.
func (s *ProvisioningService) ensureReaderHBA(ctx context.Context, inst *domain.DatabaseInstance) error {
	if s.k8sClient == nil || s.dockerClient != nil || inst.DeploymentMode == domain.ModeDocker {
		return nil
	}
	name := inst.Infra.PostgresCluster()
	var err error
	for attempt := 0; attempt < clusterUpdateAttempts; attempt++ {
		if err = s.admitReaderOnCluster(ctx, inst, name); !apierrors.IsConflict(err) {
			break
		}
	}
	return err
}

func (s *ProvisioningService) admitReaderOnCluster(ctx context.Context, inst *domain.DatabaseInstance, name string) error {
	current, err := s.k8sClient.GetCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, name)
	if err != nil {
		return fmt.Errorf(errReadClusterFmt, name, err)
	}
	cluster := current.DeepCopy()
	changed, err := k8s.EnsureReaderLogin(cluster, inst.DatabaseName)
	if err != nil || !changed {
		return err
	}
	return s.k8sClient.UpdateCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, cluster)
}

func (s *ProvisioningService) createMySQLReader(ctx context.Context, inst *domain.DatabaseInstance, password string) error {
	filed, err := s.filedCredentialPaths(inst.ProjectID)
	if err != nil {
		return err
	}
	passwords, serverCA, err := s.filedMySQLPasswords(inst.ProjectID, filed)
	if err != nil {
		return err
	}
	passwords.Reader = password
	server, err := s.mysqlServerOf()
	if err != nil {
		return err
	}
	if err := server.EnsurePlatformUsers(ctx, inst.Namespace, inst.ProjectID, inst.DatabaseName, passwords); err != nil {
		return fmt.Errorf("create the read-only login: %w", err)
	}
	record := mysqlCredentialRecord(inst, roleReader, password, serverCA)
	if err := s.vault.Put(vaultCredentialPath(inst.ProjectID, roleReader), record); err != nil {
		return fmt.Errorf("file the read-only login: %w", err)
	}
	return nil
}

const errReadClusterFmt = "read cluster %s: %w"
