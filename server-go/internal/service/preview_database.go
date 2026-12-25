package service

import (
	"context"
	"errors"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/dbscript"
	"log"
	"net"
	"net/url"

	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/pgroles"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// A preview that may read the project's database (EXC-660) gets a login of its own: a member of the project's
// read-only login, made when the preview deploys and dropped when the preview goes, so a password that code in a
// pull request kept stops working with the preview. The owner's and the app's logins never reach it.

var (
	// ErrPreviewDatabaseEngine: only a Postgres database can give a preview a read-only login for now.
	ErrPreviewDatabaseEngine = &apppreviews.DatabaseRefusal{Reason: "previews can read a Postgres database only for now; this project's database is another kind"}
	// ErrPreviewDatabaseNoReader: the project has no read-only login to build a preview's on.
	ErrPreviewDatabaseNoReader = &apppreviews.DatabaseRefusal{Reason: "the project has no read-only login yet: add one in the database settings first"}
	// ErrPreviewDatabaseNone: the project has no database a preview could read.
	ErrPreviewDatabaseNone = &apppreviews.DatabaseRefusal{Reason: "the project has no database a preview could read"}
)

// PreviewDatabase is the project's database as the previews of its apps read it (apppreviews.DatabaseAccess).
type PreviewDatabase struct{ provisioning *ProvisioningService }

var _ apppreviews.DatabaseAccess = (*PreviewDatabase)(nil)

// NewPreviewDatabase serves previews' read-only logins from the provisioning service, which learns from the source
// which previews are on record: a restore drops every other login.
func NewPreviewDatabase(provisioning *ProvisioningService, source PreviewLoginSource) *PreviewDatabase {
	provisioning.SetPreviewLogins(source)
	return &PreviewDatabase{provisioning: provisioning}
}

// Supported says why the project's database cannot give a preview a read-only login, or nil.
func (p *PreviewDatabase) Supported(ctx context.Context, projectID string) error {
	_, err := p.provisioning.previewDatabaseOf(ctx, projectID)
	return err
}

// Grant makes the preview's login and answers the connection URL it reads the database with.
func (p *PreviewDatabase) Grant(ctx context.Context, projectID, previewID string) (string, error) {
	return p.provisioning.grantPreviewDatabaseRead(ctx, projectID, previewID)
}

// Revoke drops the preview's login; one that is not there is the goal met.
func (p *PreviewDatabase) Revoke(ctx context.Context, projectID, previewID string) error {
	return p.provisioning.revokePreviewDatabaseRead(ctx, projectID, previewID)
}

// previewDatabaseOf is the project's database once it can give a preview a login.
func (s *ProvisioningService) previewDatabaseOf(ctx context.Context, projectID string) (*domain.DatabaseInstance, error) {
	inst, err := s.getInstanceBounded(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("read the project's database: %w", err)
	}
	if inst == nil || inst.NoDatabase || inst.DatabaseName == "" {
		return nil, ErrPreviewDatabaseNone
	}
	if inst.DBType != domain.PostgreSQL || inst.DocumentDB {
		return nil, ErrPreviewDatabaseEngine
	}
	filed, err := s.HasReaderLogin(projectID)
	if err != nil {
		return nil, err
	}
	if !filed {
		return nil, ErrPreviewDatabaseNoReader
	}
	return inst, nil
}

func (s *ProvisioningService) grantPreviewDatabaseRead(ctx context.Context, projectID, previewID string) (string, error) {
	role, err := pgroles.PreviewReaderRole(previewID)
	if err != nil {
		return "", err
	}
	inst, err := s.previewDatabaseOf(ctx, projectID)
	if err != nil {
		return "", err
	}
	if !domain.IsActive(inst.Status) {
		return "", databaseNotRunning(inst)
	}
	reader, err := s.vault.Get(vaultCredentialPath(projectID, roleReader))
	if err != nil || reader["host"] == "" || reader["port"] == "" || reader["database"] == "" {
		return "", errors.New("read the project's read-only login")
	}
	if err := s.fenceReaderGroup(ctx, inst); err != nil {
		return "", fmt.Errorf("keep the reader's logins to the project's database: %w", err)
	}
	password := generatePassword(32)
	verifier, err := newScramVerifier(password)
	if err != nil {
		return "", fmt.Errorf("hash the preview login's password: %w", err)
	}
	if err := s.runPreviewRoleSQL(ctx, inst, pgroles.PreviewReaderRoleSQL(role, verifier)); err != nil {
		return "", fmt.Errorf("make the preview's read-only login: %w", err)
	}
	host, err := s.previewReadHost(ctx, inst, reader["host"])
	if err != nil {
		return "", err
	}
	return previewDatabaseURL(host, reader["port"], reader["database"], role, password, inst.SSLMode), nil
}

// previewReadHost is where a preview reads. Code from a pull request can turn a session's read-only setting off, so
// where the cluster has a standby the preview reads there and cannot write whatever it sets; with one copy it reads
// the primary, and its grants are all that stop a write.
func (s *ProvisioningService) previewReadHost(ctx context.Context, inst *domain.DatabaseInstance, primaryHost string) (string, error) {
	if s.dockerClient != nil || inst.DeploymentMode == domain.ModeDocker || s.k8sClient == nil {
		return primaryHost, nil
	}
	cluster, err := s.k8sClient.GetCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, inst.Infra.PostgresCluster())
	if err != nil {
		return "", fmt.Errorf(errReadClusterFmt, inst.Infra.PostgresCluster(), err)
	}
	copies, _, err := unstructured.NestedInt64(cluster.Object, "spec", cnpgInstancesField)
	if err != nil {
		return "", fmt.Errorf("read the project's copies: %w", err)
	}
	if domain.ReplicasOf(copies) == 0 {
		return primaryHost, nil
	}
	return inst.Infra.PostgresService("ro") + "." + inst.Namespace + ".svc.cluster.local", nil
}

func (s *ProvisioningService) revokePreviewDatabaseRead(ctx context.Context, projectID, previewID string) error {
	role, err := pgroles.PreviewReaderRole(previewID)
	if err != nil {
		return err
	}
	inst, err := s.getInstanceBounded(ctx, projectID)
	if errors.Is(err, ErrProjectNotFound) {
		return nil // the project went with its database and every login in it
	}
	if err != nil {
		return fmt.Errorf("read the project's database: %w", err) // a read that failed says nothing about the login
	}
	if inst.NoDatabase || inst.DBType != domain.PostgreSQL || inst.DocumentDB {
		return nil // no Postgres database holds a login of ours
	}
	if !domain.IsActive(inst.Status) {
		return databaseNotRunning(inst)
	}
	if err := s.runPreviewRoleSQL(ctx, inst, pgroles.PreviewReaderRevokeSQL(role)); err != nil {
		return fmt.Errorf("drop the preview's read-only login: %w", err)
	}
	return nil
}

// fenceReaderGroup keeps the reader and the logins built on it to the project's database in the server's pg_hba
// before a login exists: a server made before previews read the database names the reader alone, and a preview's
// login, a member of it, would sign in to postgres and template1 and write there.
func (s *ProvisioningService) fenceReaderGroup(ctx context.Context, inst *domain.DatabaseInstance) error {
	if s.dockerClient != nil || inst.DeploymentMode == domain.ModeDocker {
		if s.dockerClient == nil {
			return errors.New("the project's host cannot be reached")
		}
		exec := s.roleSQLExecer(reconcileSpec(inst).namespace, "")
		_, err := dbscript.Shell(ctx, provisioner.ReaderGroupFenceScript(inst.DatabaseName), func(ctx context.Context, script string) (string, error) {
			return exec(ctx, []string{"sh", "-s"}, script)
		})
		return err
	}
	if s.k8sClient == nil {
		return errors.New("the project's cluster cannot be reached")
	}
	if err := s.ensureReaderHBA(ctx, inst); err != nil {
		return err
	}
	return s.awaitReaderFenceLive(ctx, inst)
}

// runPreviewRoleSQL runs the script in the project's database as the server's own superuser, as the other role SQL does.
func (s *ProvisioningService) runPreviewRoleSQL(ctx context.Context, inst *domain.DatabaseInstance, script string) error {
	if err := inst.Infra.Validate(); err != nil {
		log.Printf("preview database: %s has no usable infrastructure names: %v", inst.ProjectID, err)
		return errors.New("the project's database cannot be reached")
	}
	spec := reconcileSpec(inst)
	exec := s.roleSQLExecer(spec.namespace, inst.Infra.PostgresPrimaryPod())
	return runSuperuserRoleSQL(ctx, exec, spec.databaseName, script)
}

// previewDatabaseURL is the address the project's apps reach the database at, with the preview's own login.
func previewDatabaseURL(host, port, database, role, password, sslMode string) string {
	address := url.URL{
		Scheme:   engineNamePostgres,
		User:     url.UserPassword(role, password),
		Host:     net.JoinHostPort(host, port),
		Path:     "/" + database,
		RawQuery: url.Values{sslModeParam: {sslMode}}.Encode(),
	}
	return address.String()
}

const sslModeParam = "sslmode"

// databaseNotRunning is the refusal for a project whose database is not active: nothing can be made or dropped in it.
func databaseNotRunning(inst *domain.DatabaseInstance) error {
	return fmt.Errorf(banBusyFormat, apppreviews.ErrDatabaseUnreachable, inst.Status)
}
