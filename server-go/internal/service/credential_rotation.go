// Package service — credential rotation.
//
// Rotation changes a live database's passwords, so the order of its steps is
// the whole design. The value is recorded durably as PENDING before the
// database is touched, the statement is applied, the new password is proved
// by opening the database with it, and only then does it become the current
// credential. Every intermediate state is one a retry can finish from: either
// the statement never landed and the pending value is rolled back, or it did
// and the pending value is still there to promote.
package service

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/pgroles"
	"github.com/excalibase/provisioning-poc/internal/projectdb"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/tenantcert"
)

// rotatedPasswordLength is the length of a rotated role password.
const rotatedPasswordLength = 48

// pendingCredentialState marks a vault record as a rotation in flight. An
// operator reading the vault must be able to tell a credential the database
// accepts from one it may not have taken yet.
const pendingCredentialState = "pending"

// ErrCredentialRotationUnavailable is returned when the platform cannot
// rotate safely: without a vault there is nowhere durable to record the new
// password before the database changes, and without a verifier there is no
// evidence the rotated password works. Refusing is the point — a rotation
// that assumes either is the failure this guards against.
var ErrCredentialRotationUnavailable = errors.New("credential rotation: vault and credential verifier are both required")

// ErrResetUnfinished is a reset to a chosen password refused because an earlier
// reset left a pending password that may be the only one the database accepts.
var ErrResetUnfinished = errors.New("a previous password reset did not finish; reset again without choosing a password to complete it")

// RoleCredentialVerifier proves a password opens a project's database as a
// given role. Implemented by *TenantRoleVerifier; tests substitute their own.
type RoleCredentialVerifier interface {
	// serverCA is what a MySQL server is verified against; Postgres ignores it.
	VerifyRole(ctx context.Context, inst *domain.DatabaseInstance, username, password, serverCA string) error
}

// SetCredentialVerifier wires the check that proves a rotated password works.
// Rotation refuses to run without it.
func (s *ProvisioningService) SetCredentialVerifier(v RoleCredentialVerifier) {
	s.credVerifier = v
}

// credentialRotationTarget is one role a rotation replaces.
type credentialRotationTarget struct {
	// role is the vault path suffix under projects/{id}/credentials/.
	role string
	// username is the database role ALTER USER names. It is the vault role
	// name for the platform's own roles and inst.Username for the owner,
	// whose name is chosen per project.
	username string
	// serverCA is a MySQL project's server CA, carried into the rotated
	// record and used to verify the new password.
	serverCA string
	// password is the value the caller chose; empty has one generated.
	password string
}

// RotateCredentials replaces the passwords of every platform role filed under
// the project and returns the owner credential.
//
// Roles are rotated one at a time, in a fixed order: auth_admin, then
// excalibase_app, then excalibase_scheduler, then excalibase_reader, then excalibase_runtime, then the owner. The owner is last because it is the value
// the caller is handed — a caller is only told a rotation succeeded once every
// role behind it has been replaced and proved. cdc_watcher is deliberately not rotated: its password is baked
// into the deployed watcher workload's configuration, so changing it without
// redeploying that workload stops the project's replication.
// Rotation takes the project's lifecycle lease. Two rotations running at once
// would each mint a password over the other's pending record, which can leave
// the database requiring a value recorded nowhere. The lease is one key per project, so a rotation also
// excludes — and is excluded by — pause, resume, restore and teardown.
func (s *ProvisioningService) RotateCredentials(ctx context.Context, projectID string) (*domain.CredentialsResponse, error) {
	return s.RotateCredentialsTo(ctx, projectID, "")
}

// RotateCredentialsTo is RotateCredentials with the owner's new password chosen
// by the caller; empty has one generated. The answer carries the owner's new password and the read-only login's, this once.
func (s *ProvisioningService) RotateCredentialsTo(ctx context.Context, projectID, ownerPassword string) (*domain.CredentialsResponse, error) {
	if err := s.orgGuard.CheckProject(ctx, projectID); err != nil {
		return nil, err
	}
	if ownerPassword != "" {
		if err := ValidateDatabasePassword(ownerPassword); err != nil {
			return nil, err
		}
	}
	if s.vault == nil || s.credVerifier == nil {
		return nil, ErrCredentialRotationUnavailable
	}
	// Work from the claimed row: whatever held the project before this
	// rotation may have changed its status or its owner credential.
	inst, release, err := s.holdProject(ctx, projectID, OperationRotation, requireServable)
	if err != nil {
		return nil, err
	}
	defer release()
	// Before any record or statement: while copies are added the primary cannot commit, and an ALTER USER would
	// hold the lock new logins wait behind.
	if err := s.requireMySQLCommit(ctx, inst); err != nil {
		return nil, err
	}

	filed, err := s.filedCredentialPaths(projectID)
	if err != nil {
		return nil, err
	}
	serverCA, err := s.rotationServerCA(ctx, inst)
	if err != nil {
		return nil, err
	}
	rotated, rotateErr := s.rotateTargets(ctx, inst, filed, serverCA, ownerPassword)
	// A replica streams the new password through the WAL; only the copy its own project files is left stale.
	replicas := s.refileReplicaReaders(ctx, inst, rotated)
	// Only once every password has changed, so a copy that cannot end its
	// sessions never holds a role back on its old password; a later role
	// failing still ends the sessions of those already rotated.
	ended, endErr := s.endRotatedSessions(ctx, inst, rotated)
	if rotateErr != nil {
		return nil, errors.Join(rotateErr, endErr)
	}
	answer, err := s.rotationAnswer(ctx, projectID)
	if err != nil {
		return nil, err
	}
	answer.StaleReplicas, answer.ReplicasUnchecked = replicas.Stale, replicas.Unchecked
	answer.CopiesCatchingUp = ended.catchingUp
	// Every password has changed and is shown, this once. Sessions the primary or a ready copy could not end are
	// no clean success: the answer says so, and the error is logged for the operator.
	if endErr != nil {
		log.Printf("ERROR: rotation of %s changed the passwords but left old sessions open: %v", projectID, endErr)
		answer.OldSessionsOpen = true
	}
	return answer, nil
}

// rotateTargets replaces each role's password in order and stops at the first
// failure, returning the names of the roles it did change.
func (s *ProvisioningService) rotateTargets(ctx context.Context, inst *domain.DatabaseInstance, filed map[string]bool,
	serverCA, ownerPassword string) ([]string, error) {

	var rotated []string
	for _, target := range rotationTargets(inst, filed) {
		target.serverCA = serverCA
		if target.role == roleAdmin {
			target.password = ownerPassword
		}
		authenticatesByCertificate, err := s.authenticatesByCertificate(inst.ProjectID, target.role)
		if err != nil {
			return rotated, err
		}
		if authenticatesByCertificate {
			continue
		}
		if err := s.rotateRoleCredential(ctx, inst, target, filed); err != nil {
			return rotated, fmt.Errorf("rotate %s credential: %w", target.role, err)
		}
		rotated = append(rotated, target.username)
	}
	return rotated, nil
}

// rotationAnswer is what the caller of a rotation is told: the credentials,
// with the owner's new password and the read-only login's (when one is filed), shown once.
// The caller must not log or cache the answer.
func (s *ProvisioningService) rotationAnswer(ctx context.Context, projectID string) (*domain.CredentialsResponse, error) {
	creds, err := s.storedCredentials(ctx, projectID)
	if err != nil {
		return nil, err
	}
	shown := withoutPasswords(creds)
	shown.Password = creds.Password
	shown.ReaderPassword = creds.ReaderPassword
	return shown, nil
}

// endRotatedSessions ends the sessions opened with the rotated roles' old passwords.
func (s *ProvisioningService) endRotatedSessions(ctx context.Context, inst *domain.DatabaseInstance, rotated []string) (sessionEndOutcome, error) {
	if len(rotated) == 0 || !s.endsSessionsOnRotation(ctx) {
		return sessionEndOutcome{}, nil
	}
	outcome, err := s.endRoleSessions(ctx, inst, rotated)
	if err != nil {
		return outcome, fmt.Errorf("the passwords changed but the sessions opened with the old ones were not all ended: %w", err)
	}
	return outcome, nil
}

// authenticatesByCertificate reports whether a platform role's record carries
// the client certificate pg_hba admits it by (EXC-410). Such a role has no
// password to rotate; its certificate is renewed instead.
func (s *ProvisioningService) authenticatesByCertificate(projectID, role string) (bool, error) {
	if role == roleAdmin {
		return false, nil
	}
	record, err := s.vault.Get(vaultCredentialPath(projectID, role))
	if err != nil {
		return false, fmt.Errorf("read %s credential: %w", role, err)
	}
	_, err = tenantcert.FromRecord(record)
	return err == nil, nil
}

// rotationTargets lists the roles to replace, in the order they are replaced.
// A platform role with no credential filed in vault is skipped: the platform
// never created it, nothing caches it, and ALTER USER on a role the database
// does not have would fail the whole rotation.
func rotationTargets(inst *domain.DatabaseInstance, filed map[string]bool) []credentialRotationTarget {
	targets := make([]credentialRotationTarget, 0, 4)
	for _, role := range []string{roleAuthAdmin, roleApp, roleScheduler, roleReader, roleRuntime} {
		if filed[vaultCredentialPath(inst.ProjectID, role)] {
			targets = append(targets, credentialRotationTarget{role: role, username: role})
		}
	}
	return append(targets, credentialRotationTarget{
		role: roleAdmin, username: inst.Username,
	})
}

// filedCredentialPaths is every credential path the project holds, read once
// per rotation. Presence is decided by List rather than by a failed Get, so a
// vault that cannot be read fails the rotation instead of reading as a project
// with nothing recorded.
func (s *ProvisioningService) filedCredentialPaths(projectID string) (map[string]bool, error) {
	paths, err := s.vault.List(vaultCredentialPrefix(projectID))
	if err != nil {
		return nil, fmt.Errorf("list project credentials: %w", err)
	}
	filed := make(map[string]bool, len(paths))
	for _, p := range paths {
		filed[p] = true
	}
	return filed, nil
}

// psqlStopOnError makes psql stop at the first failed statement of a script.
const psqlStopOnError = "ON_ERROR_STOP=1"

// rotateRoleCredential runs one role through the rotation sequence. It is
// idempotent: a run that finds a pending record left by an interrupted
// attempt adopts that password instead of minting a new one, so repeated
// retries converge on a single value rather than chasing the database with
// a fresh password each time.
func (s *ProvisioningService) rotateRoleCredential(ctx context.Context, inst *domain.DatabaseInstance,
	target credentialRotationTarget, filed map[string]bool) error {

	pendingPath := vaultPendingCredentialPath(inst.ProjectID, target.role)
	// A password the caller chose wins over one an interrupted attempt left.
	if target.password != "" && filed[pendingPath] {
		return ErrResetUnfinished
	}
	if err := s.databaseReachable(ctx, inst, target, filed[pendingPath]); err != nil {
		return err
	}
	password := target.password
	if password == "" {
		resumed, err := s.resumePendingPassword(pendingPath, filed[pendingPath])
		if err != nil {
			return err
		}
		password = resumed
	}
	if password == "" || password == target.password {
		if password == "" {
			password = rotatedPassword(target.role)
		}
		record := roleCredentialRecord(inst, target.username, password, target.serverCA)
		record["state"] = pendingCredentialState
		if err := s.vault.Put(pendingPath, record); err != nil {
			return fmt.Errorf("record pending credential: %w", err)
		}
	}

	if err := s.applyAndVerify(ctx, inst, target, password, pendingPath); err != nil {
		return err
	}
	if err := s.syncOwnerSecret(ctx, inst, target, password); err != nil {
		return err
	}
	return s.promoteCredential(ctx, inst, target, password, pendingPath)
}

// databaseReachable asks, before a fresh rotation changes anything, whether the platform can reach the database at
// all, with the credential on file. The password is altered through the engine's exec path, which needs no network,
// so a database the platform cannot dial would be altered and then fail its proof twice over, leaving the customer on
// a password the record does not hold. Only "not there to answer" stops the rotation; a refused or missing record
// does not, since a rotation is how a stale record is mended.
func (s *ProvisioningService) databaseReachable(ctx context.Context, inst *domain.DatabaseInstance, target credentialRotationTarget, resuming bool) error {
	if resuming {
		return nil
	}
	record, err := s.vault.Get(vaultCredentialPath(inst.ProjectID, target.role))
	if err != nil || record["password"] == "" {
		return nil
	}
	if err := s.credVerifier.VerifyRole(ctx, inst, target.username, record["password"], target.serverCA); errors.Is(err, ErrDatabaseUnavailable) {
		return fmt.Errorf("the database cannot be reached, so the %s password was not changed; try again shortly: %w", target.role, err)
	}
	return nil
}

// syncOwnerSecret keeps the cluster's owner Secret on the admin password; a target with no such Secret skips it.
func (s *ProvisioningService) syncOwnerSecret(ctx context.Context, inst *domain.DatabaseInstance, target credentialRotationTarget, password string) error {
	if target.role != roleAdmin {
		return nil
	}
	return s.syncClusterOwnerSecret(ctx, inst, target.username, password)
}

// applyAndVerify runs the ALTER and then asks the database whether the new
// password opens it. When it does, the rotation continues whatever the
// statement reported.
//
// When it does not, the pending record may still be the only value that opens
// the database — an earlier attempt's ALTER may have landed before this one
// ever ran. A failed statement proves nothing about that: a restarting pod, a
// paused project, an exec timeout and a genuinely rejected statement all look
// the same from here. The one sound piece of evidence that nothing changed is
// the CURRENTLY recorded credential still opening the database, so that is
// what is asked, and only that answer allows the pending record to go.
func (s *ProvisioningService) applyAndVerify(ctx context.Context, inst *domain.DatabaseInstance,
	target credentialRotationTarget, password, pendingPath string) error {

	alterErr := s.alterRolePassword(ctx, inst, target.username, password)
	verifyErr := s.credVerifier.VerifyRole(ctx, inst, target.username, password, target.serverCA)
	if verifyErr == nil {
		return nil
	}
	if errors.Is(alterErr, provisioner.ErrStatementUnconfirmed) {
		// The statement was sent and not seen to end: it may land later, whatever the recorded credential opens now,
		// so the pending record is the only place that holds the password the database may come to require.
		log.Printf("WARN: the %s password change of %s was not confirmed: %v", target.role, inst.ProjectID, verifyErr)
		return fmt.Errorf("%w; the new password is kept as pending and the next reset finishes it", alterErr)
	}
	if !s.recordedCredentialStillOpensTheDatabase(ctx, inst, target) {
		return fmt.Errorf("rotated %s credential could not be proved and neither could the recorded one, "+
			"so the pending credential is kept for a retry: %w", target.role, errors.Join(alterErr, verifyErr))
	}
	if err := s.vault.Delete(pendingPath); err != nil {
		return fmt.Errorf("roll back pending credential: %w", err)
	}
	return fmt.Errorf("rotate %s password: %w", target.role, errors.Join(alterErr, verifyErr))
}

// recordedCredentialStillOpensTheDatabase reports whether the credential the
// platform currently has on file for the role still works. True is the proof
// that this attempt's ALTER did not take effect. Anything that leaves the
// answer unknown — an unreadable record, a record with no password, a failed
// connection — is not proof, and reads as false.
func (s *ProvisioningService) recordedCredentialStillOpensTheDatabase(ctx context.Context,
	inst *domain.DatabaseInstance, target credentialRotationTarget) bool {

	record, err := s.vault.Get(vaultCredentialPath(inst.ProjectID, target.role))
	if err != nil || record["password"] == "" {
		return false
	}
	return s.credVerifier.VerifyRole(ctx, inst, target.username, record["password"], target.serverCA) == nil
}

// promoteCredential makes the proved password the current one: the vault copy
// first, and the pending record last. The pending record is removed only once
// the vault holds the new value, so an interruption in between leaves a retry
// something to finish from.
func (s *ProvisioningService) promoteCredential(ctx context.Context, inst *domain.DatabaseInstance,
	target credentialRotationTarget, password, pendingPath string) error {

	record := roleCredentialRecord(inst, target.username, password, target.serverCA)
	// A rotation does not set the database's grants, so it keeps what the record said of them.
	if current, err := s.vault.Get(vaultCredentialPath(inst.ProjectID, target.role)); err == nil {
		if grants, ok := current[mysqlGrantsKey]; ok {
			record[mysqlGrantsKey] = grants
		}
	}
	if err := s.vault.Put(vaultCredentialPath(inst.ProjectID, target.role), record); err != nil {
		return fmt.Errorf("promote credential: %w", err)
	}
	if err := s.vault.Delete(pendingPath); err != nil {
		return fmt.Errorf("clear pending credential: %w", err)
	}
	// Announced per role, as each one lands. Holding the announcement until
	// the whole rotation finishes would leave a consumer of an already
	// replaced role serving a dead password for the rest of its TTL whenever
	// a later role fails.
	s.announceCredentialRotation(ctx, inst.ProjectID, target.role)
	for _, observer := range s.credentialObservers {
		observer.CredentialsRotated(inst.ProjectID)
	}
	return nil
}

// resumePendingPassword returns the password an interrupted rotation already
// recorded. filed says whether the project's credential listing contains the
// pending path, so an absent record is told apart from a vault that cannot be
// read: the first means there is nothing to resume, the second fails the
// rotation rather than minting a second password over the first.
func (s *ProvisioningService) resumePendingPassword(pendingPath string, filed bool) (string, error) {
	if !filed {
		return "", nil
	}
	record, err := s.vault.Get(pendingPath)
	if err != nil {
		return "", fmt.Errorf("read pending credential: %w", err)
	}
	password := record["password"]
	if password == "" {
		return "", errors.New("pending credential record carries no password")
	}
	return password, nil
}

// alterRolePassword sets one role's password in the project's database.
// Re-running it with the same password leaves that password working (only the
// salt changes), which is what makes a retried rotation safe.
//
// The statement carries the password's SCRAM verifier, never the password,
// because Postgres logs a failed statement. A failing psql can echo what it
// could not run, so the error is scrubbed of the verifier before it can reach a
// log line or an API response.
// The statement is streamed on stdin, never passed as an exec argument: the
// client puts every argument into the exec request's URL, where the API
// server records it in its audit log.
func (s *ProvisioningService) alterRolePassword(ctx context.Context, inst *domain.DatabaseInstance, username, password string) error {
	if inst.DBType == domain.MySQL {
		mysql, err := s.mysqlServerOf()
		if err != nil {
			return err
		}
		return mysql.SetUserPassword(ctx, inst.Namespace, inst.ProjectID, username, password)
	}
	verifier, err := newScramVerifier(password)
	if err != nil {
		return fmt.Errorf("hash the password of %s: %w", username, err)
	}
	sqlText := pgroles.PinnedSearchPath + pgroles.QuietSessionSQL() + alterRolePasswordSQL(username, verifier) + "\n"
	psql := []string{"psql", "-U", defaultPostgresSuperuser, "-q", "-v", psqlStopOnError, "-f", "-"}
	switch {
	case inst.DeploymentMode == domain.ModeDocker && s.dockerClient != nil:
		_, err = s.dockerClient.ExecInContainerStdin(ctx, inst.Namespace, psql, sqlText)
	case s.k8sClient != nil:
		var primary string
		if primary, err = clusterPrimary(ctx, s.k8sClient, inst); err != nil {
			return err
		}
		_, err = s.k8sClient.ExecInPodStdin(ctx, inst.Namespace, primary, "postgres", psql, sqlText)
	default:
		return ErrCredentialRotationUnavailable
	}
	if err != nil {
		return withoutVerifiers(errors.New(redactSecret(err.Error(), password)))
	}
	return nil
}

// redactedMarker replaces a secret wherever one would otherwise be reported.
const redactedMarker = "[redacted]"

// redactSecret removes every occurrence of secret from text.
func redactSecret(text, secret string) string {
	if secret == "" {
		return text
	}
	return strings.ReplaceAll(text, secret, redactedMarker)
}

// announceCredentialRotation tells the data plane to drop the credentials it
// caches for the project. It reuses the policy-change subject every other
// cache-invalidating change travels on, so consumers need one subscription.
func (s *ProvisioningService) announceCredentialRotation(ctx context.Context, projectID, role string) {
	if s.projectEvents == nil {
		return
	}
	s.projectEvents.PublishPolicyChange(ctx, domain.PolicyChangeEvent{
		ProjectID: projectID,
		Kind:      domain.CredentialChangeKind,
		Resource:  role,
		Op:        domain.OpChangeUpdate,
	})
}

// rotationServerCA is the CA a MySQL project's server presents now; Postgres
// projects have none to carry.
func (s *ProvisioningService) rotationServerCA(ctx context.Context, inst *domain.DatabaseInstance) (string, error) {
	if inst.DBType != domain.MySQL {
		return "", nil
	}
	mysql, err := s.mysqlServerOf()
	if err != nil {
		return "", err
	}
	return mysql.ServerCA(ctx, inst.Namespace, inst.ProjectID)
}

// roleCredentialRecord builds the vault record for a role, in the shape
// provisioning files credentials in.
func roleCredentialRecord(inst *domain.DatabaseInstance, username, password, serverCA string) map[string]string {
	if inst.DBType == domain.MySQL {
		return mysqlCredentialRecord(inst, username, password, serverCA)
	}
	port := 5432
	if inst.Port != nil {
		port = *inst.Port
	}
	return map[string]string{
		"host":     inst.Host,
		"port":     strconv.Itoa(port),
		"database": inst.DatabaseName,
		"username": username,
		"password": password,
	}
}

// vaultPendingCredentialPath is where a rotation records a password before
// the database is changed. It sits under the project's credential prefix so
// a teardown's prefix delete clears it, and in its own "pending" segment so
// it can never be mistaken for a role's current credential.
func vaultPendingCredentialPath(projectID, role string) string {
	return vaultCredentialPrefix(projectID) + "pending/" + role
}

// TenantRoleVerifier proves a rotated password by opening the project's
// database with it — the only authority on whether an ALTER took effect.
// It honours the same SCHEMA_DB_* overrides the schema and migration paths
// use, so a local port-forward is verified rather than a service name.
type TenantRoleVerifier struct {
	overrides dsnOverrides
	timeout   time.Duration
}

// NewTenantRoleVerifier builds the verifier rotation runs in production.
func NewTenantRoleVerifier() *TenantRoleVerifier {
	return &TenantRoleVerifier{
		overrides: dsnOverrides{
			host:    os.Getenv("SCHEMA_DB_HOST"),
			port:    os.Getenv("SCHEMA_DB_PORT"),
			sslmode: os.Getenv("SCHEMA_DB_SSLMODE"),
		},
		timeout: defaultProbeTimeout,
	}
}

// VerifyRole opens the project's database as username with password and runs
// a trivial query. Errors name the role and nothing else — the connection
// string carries the password being proved.
func (v *TenantRoleVerifier) VerifyRole(ctx context.Context, inst *domain.DatabaseInstance, username, password, serverCA string) error {
	if inst.DBType == domain.MySQL {
		return v.verifyMySQLUser(ctx, inst, username, password, serverCA)
	}
	overrides := v.overrides
	if overrides.sslmode == "" && overrides.host == "" && inst.SSLMode != "" {
		overrides.sslmode = inst.SSLMode
	}
	dsn, err := buildTenantDSN(roleCredentialRecord(inst, username, password, ""), overrides)
	if err != nil {
		return fmt.Errorf("open project database as %s: connection could not be established", username)
	}
	db, err := projectdb.OpenPostgres(dsn, projectdb.ProbeIOTimeout)
	if err != nil {
		return fmt.Errorf("open project database as %s: connection could not be established", username)
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(ctx, v.timeout)
	defer cancel()
	var one int
	if err := db.QueryRowContext(ctx, probeSQL).Scan(&one); err != nil {
		return classifyProbeError(username, err)
	}
	return nil
}

// ErrDatabaseUnavailable is a probe that met a database not there to answer: restarting, refusing or dropping the
// connection. It says nothing about the password, so a caller that can wait may try again; every other failure
// of a probe, a wrong password above all, is final.
var ErrDatabaseUnavailable = errors.New("the database is not available")

// pgRestartCodes are the SQLSTATEs of a server going down or not yet taking connections: 57P01 admin shutdown,
// 57P02 crash shutdown, 57P03 cannot connect now.
var pgRestartCodes = map[pq.ErrorCode]bool{"57P01": true, "57P02": true, "57P03": true}

// classifyProbeError words a failed probe for the caller: the role and nothing else (the driver's text can carry
// the password), wrapping ErrDatabaseUnavailable when the cause is the database being unavailable.
func classifyProbeError(role string, err error) error {
	message := fmt.Sprintf("rotated %s credential did not open the project database", role)
	if probeUnavailable(err) {
		return fmt.Errorf(namedFormat, ErrDatabaseUnavailable, message)
	}
	return errors.New(message)
}

// mysqlShutdownCode is 1053, a server shutting down; 1045 (access denied) and every other server answer is final.
const mysqlShutdownCode = 1053

func probeUnavailable(err error) bool {
	var pgErr *pq.Error
	if errors.As(err, &pgErr) {
		return pgRestartCodes[pgErr.Code]
	}
	var myErr *mysql.MySQLError
	if errors.As(err, &myErr) {
		return myErr.Number == mysqlShutdownCode
	}
	if errors.Is(err, mysql.ErrInvalidConn) {
		return true
	}
	var netErr net.Error
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, driver.ErrBadConn) || errors.As(err, &netErr)
}

// rotatedPassword is a new password for a role. The owner's is shown to the
// customer, so it is hex: it never starts with a character a spreadsheet or a
// command line would misread.
func rotatedPassword(role string) string {
	if role == roleAdmin {
		return provisioner.NewOwnerPassword()
	}
	return generatePassword(rotatedPasswordLength)
}

// requireMySQLCommit refuses, for a MySQL project, while its primary cannot commit; other engines pass.
func (s *ProvisioningService) requireMySQLCommit(ctx context.Context, inst *domain.DatabaseInstance) error {
	if inst.DBType != domain.MySQL {
		return nil
	}
	mysql, err := s.mysqlServerOf()
	if err != nil {
		return err
	}
	return mysql.RequireCommit(ctx, inst.Namespace, inst.ProjectID)
}
