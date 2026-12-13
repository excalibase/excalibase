package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"strconv"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/pgroles"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/tenantcert"
)

// Role names the platform creates in every project database. They are also
// the vault path suffixes credentials are filed under.
const (
	roleAdmin     = "admin"
	roleAuthAdmin = "auth_admin"
	roleApp       = "excalibase_app"
	roleWatcher   = "cdc_watcher"
	// roleReader is the SELECT-only login the read address names (EXC-675).
	roleReader = pgroles.ReaderRole
	// roleRuntime is the login apps and functions connect with (EXC-765).
	roleRuntime = pgroles.RuntimeRole
)

// ErrProjectRegistrationInvalid is returned when a caller asks to register a
// project without the minimum identity (a project id).
var ErrProjectRegistrationInvalid = errors.New("project registration: project id is required")

// ErrProjectCredentialsExist is returned when a project being registered
// already has credentials filed in vault under its id.
var ErrProjectCredentialsExist = errors.New("project registration: credentials already exist for this project id")

// ProjectRegistrar turns a live database into a project the API can serve.
// Implemented by *ProvisioningService; the backup adapters depend on this
// narrow surface so a restore finishes exactly the way a provision does.
type ProjectRegistrar interface {
	RegisterProject(ctx context.Context, inst *domain.DatabaseInstance, opts RegistrationOptions) error
	// CarryRestoredSettings gives a restored copy the source's API settings,
	// which live in the platform database rather than in the backup.
	// What it writes outside the platform database (the copy's MFA key) is
	// registered for removal on pc, which may be nil.
	CarryRestoredSettings(ctx context.Context, pc *provisioner.ProvisionContext, sourceID, targetID string) error
}

// ErrRestoredSettingsNotConfigured refuses a restore when the platform has no
// way to carry the source's API settings: a copy without them refuses every
// signed-in query, so it must not be activated (EXC-639).
var ErrRestoredSettingsNotConfigured = errors.New("restore: the source's API settings cannot be carried to the copy")

// SetRestoredSettings wires where a restored copy's API settings are copied
// from and to.
func (s *ProvisioningService) SetRestoredSettings(r storage.RestoredSettingsStore) {
	s.restoredSettings = r
}

// SetMigrationHistory wires where a restored copy's migration history is copied.
func (s *ProvisioningService) SetMigrationHistory(h MigrationHistoryCopier) {
	s.migrationHistory = h
}

// CarryRestoredSettings copies the source's API settings onto the copy, then
// evicts whatever the data plane cached of the copy while it had none.
func (s *ProvisioningService) CarryRestoredSettings(ctx context.Context, pc *provisioner.ProvisionContext, sourceID, targetID string) error {
	if s.restoredSettings == nil {
		return ErrRestoredSettingsNotConfigured
	}
	if s.migrationHistory == nil {
		return ErrMigrationHistoryNotConfigured
	}
	if err := s.restoredSettings.CopyRestoredSettings(ctx, sourceID, targetID); err != nil {
		return err
	}
	if err := s.carryMFAKey(ctx, pc, sourceID, targetID); err != nil {
		return err
	}
	// The schema arrives with the data; the history that built it does not.
	if err := s.migrationHistory.CopyMigrationHistory(ctx, sourceID, targetID); err != nil {
		return err
	}
	s.AnnounceDatabaseReplaced(ctx, targetID)
	return nil
}

// ProjectEventPublisher is notified once a project becomes usable, so the
// data plane drops any cache it holds for that project id. *PolicyChangePublisher
// satisfies it.
type ProjectEventPublisher interface {
	PublishPolicyChange(ctx context.Context, evt domain.PolicyChangeEvent)
}

// RegistrationOptions tunes how a project's credentials are established.
type RegistrationOptions struct {
	// ResetRolePasswords re-sets the platform roles' passwords after creating
	// them. Required for a restored cluster, whose roles arrived from the
	// source project with the source's passwords.
	ResetRolePasswords bool
	// ResetAdminPassword additionally re-sets the admin/owner role's password
	// to inst.Password. Docker restores need it: the seeded data directory
	// keeps the source's superuser password and ignores the container's
	// POSTGRES_PASSWORD env.
	ResetAdminPassword bool
	// Context threads an in-flight provision's rollback registry. When nil,
	// RegisterProject owns a private one and rolls it back on failure.
	Context *provisioner.ProvisionContext
	// RowAlreadyCreated says the project row was created earlier in this
	// operation — the provision pipeline inserts it up front so its stages
	// are observable. Registration then updates that row instead of
	// creating it. A restore leaves this false, so a target id that is
	// already registered is refused instead of repointing its owner's
	// project (EXC-415).
	RowAlreadyCreated bool
	// Unverified persists the project as RESTORING instead of ACTIVE. The
	// caller flips it once it has proved the database answers a query with
	// the credentials this registration filed, so a restore that recovered
	// nothing never surfaces as a usable project (EXC-401).
	Unverified bool
	// LoadingHeldBackup files an Unverified database as being loaded from a held backup (EXC-944), in the same write
	// that makes it RESTORING and under the build's lease, so a recovery pass can tell it from other restores.
	LoadingHeldBackup bool
	// AddingDatabase registers a database added to a project created without
	// one: once the row is ACTIVE again the project is recorded as having its
	// database, and a failure to record that fails the registration (EXC-426).
	AddingDatabase bool
}

// SetActivityRecorder wires the last-seen writer. Optional: without it a newly
// registered project simply has no activity marker until its first API call.
func (s *ProvisioningService) SetActivityRecorder(r *ActivityRecorder) {
	s.activity = r
}

// SetProjectEventPublisher wires the NATS publisher used to announce a newly
// registered project. Optional; nil means no announcement.
func (s *ProvisioningService) SetProjectEventPublisher(p ProjectEventPublisher) {
	s.projectEvents = p
}

// RegisterProject is the single path that makes a project usable, shared by
// provisioning and by restore. In order: engine roles + vault credentials,
// the ACTIVE instance row, the project-created event and the activity marker.
//
// Nothing is persisted until credentials are in place, so a failure leaves no
// half-project: the caller sees an error, the row is absent, and the database
// (namespace or container) stays up for inspection.
func (s *ProvisioningService) RegisterProject(ctx context.Context, inst *domain.DatabaseInstance, opts RegistrationOptions) error {
	if inst == nil || inst.ProjectID == "" {
		return ErrProjectRegistrationInvalid
	}
	pc, owned := opts.Context, false
	if pc == nil {
		pc = provisioner.NewProvisionContext(func(domain.ProvisioningStage) {}, func(string) {})
		owned = true
	}
	if err := s.setupProjectCredentials(ctx, inst, opts, pc); err != nil {
		return rollbackIfOwned(ctx, pc, owned, err)
	}
	// A DocumentDB project's extension is created before the project is
	// recorded as anything a caller may use. A failure here fails the whole
	// registration, so a project is never reported ACTIVE with DocumentDB on
	// a database that does not have it (EXC-409).
	if err := s.enableDocumentDB(ctx, inst, pc); err != nil {
		return rollbackIfOwned(ctx, pc, owned, err)
	}
	if opts.Unverified {
		markProjectRestoring(inst)
		if opts.LoadingHeldBackup {
			inst.CurrentStep = domain.RestoreStepLoadingHeldBackup
		}
	} else {
		markProjectActive(inst)
	}
	if err := s.persistProjectRow(ctx, inst, opts); err != nil {
		return rollbackIfOwned(ctx, pc, owned, fmt.Errorf("persist project row: %w", err))
	}
	if err := s.scheduleBackups(ctx, inst, pc); err != nil {
		return rollbackIfOwned(ctx, pc, owned, err)
	}
	// Last of anything that can fail: nothing sets the flag back, so a failure
	// after it would leave a project that says it has a database it does not.
	if err := s.markDatabaseAdded(inst, opts); err != nil {
		return rollbackIfOwned(ctx, pc, owned, err)
	}
	s.announceRegisteredProject(ctx, inst)
	return nil
}

// announceRegisteredProject tells the rest of the platform. The project is
// registered by now, so a panic here must not roll it back.
func (s *ProvisioningService) announceRegisteredProject(ctx context.Context, inst *domain.DatabaseInstance) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("ERROR: announce project %s panicked: %v\n%s", inst.ProjectID, r, debug.Stack())
		}
	}()
	s.announceProject(ctx, inst)
}

// persistProjectRow writes the registered project. Creating is the default so
// an id that is already registered is a conflict; only an operation that
// created the row itself earlier may update it.
//
// A create here is a new project taking one of its organisation's slots — a
// restore is a creation as much as a provision is — so it goes through the
// same limited insert, at the organisation's current plan. An update does
// not: the slot was taken when the provision pipeline inserted the row.
func (s *ProvisioningService) persistProjectRow(ctx context.Context, inst *domain.DatabaseInstance, opts RegistrationOptions) error {
	if opts.RowAlreadyCreated {
		return s.store.Update(inst)
	}
	tier, err := s.orgTier(ctx, inst.OrgID)
	if err != nil {
		return err
	}
	inst.Tier = tier
	return s.createProjectRow(ctx, inst, tier)
}

// markDatabaseAdded records that a project created without a database now
// has one. It runs after everything else registration does, so the database
// routes open only once there is a registered database behind them.
func (s *ProvisioningService) markDatabaseAdded(inst *domain.DatabaseInstance, opts RegistrationOptions) error {
	if !opts.AddingDatabase {
		return nil
	}
	databases, ok := s.store.(storage.ProjectDatabaseStore)
	if !ok {
		return errStoreCannotAddDatabase
	}
	if err := databases.MarkDatabaseAdded(inst.ProjectID); err != nil {
		return fmt.Errorf("record the added database: %w", err)
	}
	inst.NoDatabase = false
	return nil
}

// rollbackIfOwned runs the compensations RegisterProject registered itself.
// When the context came from a caller (a provision in flight), that caller
// runs the rollback as part of its own failure handling.
func rollbackIfOwned(ctx context.Context, pc *provisioner.ProvisionContext, owned bool, err error) error {
	if owned {
		pc.Rollback(ctx)
	}
	return err
}

// markProjectRestoring stamps the not-yet-proved state a restore registers
// its target in. The row exists (so DELETE and the busy checks can see it)
// but no caller may treat it as a working project.
func markProjectRestoring(inst *domain.DatabaseInstance) {
	markProjectActive(inst)
	inst.Status = string(domain.StatusRestoring)
	inst.CurrentStage = domain.StatusRestoring
	// DELETE is an abandoned restore's only way out; protection starts at ACTIVE.
	inst.DeletionProtection = nil
}

// markProjectActive stamps the terminal provisioning state onto the row.
func markProjectActive(inst *domain.DatabaseInstance) {
	inst.Status = "ACTIVE"
	inst.CurrentStage = domain.StageCompleted
	inst.CurrentStep = ""
	if inst.DeletionProtection == nil {
		inst.DeletionProtection = boolPtr(true)
	}
	if inst.PoolerEnabled == nil {
		inst.PoolerEnabled = boolPtr(false)
	}
	now := &domain.FlexTime{Time: time.Now()}
	if inst.CreatedAt == nil {
		inst.CreatedAt = now
	}
	inst.UpdatedAt = now
	inst.LastHealthCheck = now
}

// setupProjectCredentials creates the platform roles and files their
// credentials, the owner's among them, in vault. The vault is the only place
// the owner credential is kept, so without one registration is refused.
// Role creation is skipped when the platform has no way to execute SQL in the
// project's database.
func (s *ProvisioningService) setupProjectCredentials(ctx context.Context, inst *domain.DatabaseInstance, opts RegistrationOptions, pc *provisioner.ProvisionContext) error {
	if s.vault == nil || s.vault.Sealed() {
		return pc.Fail(fmt.Errorf("%w: the vault is not available", ErrOwnerCredentialUnavailable))
	}
	if inst.DBType == domain.MySQL {
		return s.setupMySQLCredentials(ctx, inst, pc)
	}
	port := 5432
	if inst.Port != nil {
		port = *inst.Port
	}
	spec := projectRoleSpec{
		projectID:      inst.ProjectID,
		infra:          inst.Infra,
		namespace:      inst.Namespace,
		host:           inst.Host,
		port:           port,
		databaseName:   inst.DatabaseName,
		adminUsername:  inst.Username,
		adminPassword:  inst.Password,
		resetPasswords: opts.ResetRolePasswords,
		resetAdmin:     opts.ResetAdminPassword,
		restored:       inst.RestoredFromProjectID != "",
		documentDB:     inst.DocumentDB,
	}
	canExecSQL := (s.k8sClient != nil) || (s.dockerClient != nil)
	if !canExecSQL {
		return s.fileOwnerCredential(spec, pc)
	}
	return s.createProjectRoles(ctx, spec, s.newProjectRoleCredentials(ctx), pc)
}

// projectRoleCredentials holds the generated passwords for the roles
// createProjectRoles creates.
type projectRoleCredentials struct {
	authPassword      string
	appPassword       string
	watcherPassword   string
	schedulerPassword string
	// readerPassword is empty unless the project gets the SELECT-only login.
	readerPassword string
	// runtimePassword is empty unless the project's apps get a login of their own (EXC-765).
	runtimePassword string
}

// newProjectRoleCredentials mints the platform roles' passwords; the reader
// only while its feature is on (EXC-675).
func (s *ProvisioningService) newProjectRoleCredentials(ctx context.Context) projectRoleCredentials {
	creds := projectRoleCredentials{
		authPassword:      generatePassword(32),
		appPassword:       generatePassword(32),
		watcherPassword:   generatePassword(32),
		schedulerPassword: generatePassword(32),
	}
	if features.Enabled(ctx, s.flags, features.DBReadRole) {
		creds.readerPassword = generatePassword(32)
	}
	creds.runtimePassword = generatePassword(32)
	return creds
}

// announceProject publishes the project-created event and seeds the activity
// marker so a freshly registered project is not immediately idle-paused.
func (s *ProvisioningService) announceProject(ctx context.Context, inst *domain.DatabaseInstance) {
	if s.projectEvents != nil {
		s.projectEvents.PublishPolicyChange(ctx, domain.PolicyChangeEvent{
			ProjectID: inst.ProjectID,
			Kind:      "project",
			Op:        "create",
		})
	}
	if s.activity != nil {
		s.activity.Record(ctx, inst.ProjectID, activitySourceFor(inst))
	}
	// The namespace already has the safe floor quota; a failure here is retried
	// by the next plan change or app deploy rather than failing a live project.
	if s.quotaSync != nil {
		if err := s.quotaSync(ctx, inst.ProjectID); err != nil {
			log.Printf("WARN: size the namespace quota of %s from its plan: %v", inst.ProjectID, err)
		}
	}
}

func activitySourceFor(inst *domain.DatabaseInstance) domain.ActivitySource {
	if inst.RestoredFromProjectID != "" {
		return domain.ActivitySourceBackup
	}
	return domain.ActivitySourceAPI
}

// projectRoleSpec describes the database the platform roles are created in.
// Built from a provision result or from a restored cluster.
type projectRoleSpec struct {
	projectID      string
	infra          domain.InfraNames
	namespace      string
	host           string
	port           int
	databaseName   string
	adminUsername  string
	adminPassword  string
	resetPasswords bool
	resetAdmin     bool
	// restored is a copy registered from another project's backup: what the
	// source issued its end users must not open it (EXC-635).
	restored bool
	// documentDB projects run no watcher on a single host.
	documentDB bool
}

// createProjectRoles executes the role SQL in the project's database and files
// every credential in vault, registering a compensation per vault write so a
// later failure cannot strand secrets.
func (s *ProvisioningService) createProjectRoles(ctx context.Context, spec projectRoleSpec, creds projectRoleCredentials, pc *provisioner.ProvisionContext) error {
	pc.SetStage(domain.StageRoleCreation)

	if err := s.fileOwnerCredential(spec, pc); err != nil {
		return err
	}

	pc.SetStep("exec CREATE ROLE in database")
	if err := s.execProjectRoleSQL(ctx, spec, creds); err != nil {
		return pc.Fail(err)
	}

	pc.SetStep("issue platform role certificates")
	certificates, err := s.issueRoleCertificates(ctx, spec.namespace, spec.projectID)
	if err != nil {
		return pc.Fail(err)
	}

	passwords := map[string]string{
		roleAuthAdmin: creds.authPassword,
		roleApp:       creds.appPassword,
		roleWatcher:   creds.watcherPassword,
		roleScheduler: creds.schedulerPassword,
		roleReader:    creds.readerPassword,
		roleRuntime:   creds.runtimePassword,
	}
	for _, role := range []string{roleAuthAdmin, roleApp, roleWatcher, roleScheduler, roleReader, roleRuntime} {
		if passwords[role] == "" {
			continue
		}
		pc.SetStep("store " + role + " credentials")
		record := specCredentialRecord(spec, role, passwords[role])
		if material, ok := certificates[role]; ok {
			record = material.AddTo(record)
		}
		if err := s.putCredentialRecord(spec.projectID, role, record, pc); err != nil {
			return pc.Fail(err)
		}
	}

	log.Printf("Created project roles for %s and stored in vault", spec.projectID)
	return s.deployWatcher(ctx, spec, pc, certificates[roleWatcher], creds.watcherPassword)
}

// fileOwnerCredential files the owner credential in vault under a project id
// that holds no credentials yet.
func (s *ProvisioningService) fileOwnerCredential(spec projectRoleSpec, pc *provisioner.ProvisionContext) error {
	if err := s.assertNoStoredCredentials(spec.projectID); err != nil {
		return pc.Fail(err)
	}
	pc.SetStep("store admin credentials")
	record := specCredentialRecord(spec, spec.adminUsername, spec.adminPassword)
	if err := s.putCredentialRecord(spec.projectID, roleAdmin, record, pc); err != nil {
		return pc.Fail(err)
	}
	return nil
}

// execProjectRoleSQL runs the role SQL in the project's database.
func (s *ProvisioningService) execProjectRoleSQL(ctx context.Context, spec projectRoleSpec, creds projectRoleCredentials) error {
	exec := s.roleSQLExecer(spec.namespace, spec.infra.PostgresPrimaryPod())
	roleSQL, err := projectRoleSQL(spec, creds, s.publicationName)
	if err != nil {
		return err
	}
	return runSuperuserRoleSQL(ctx, exec, spec.databaseName, registrationScripts(roleSQL, "")...)
}

// projectRoleSQL pins the search_path and refuses platform role names a
// customer took, then runs the create-if-absent platform role SQL, the owner's
// own role management and access to what the platform role creates, then the password reset when the cluster
// arrived with roles already in it. Roles the owner created are left as the
// backup had them.
func projectRoleSQL(spec projectRoleSpec, creds projectRoleCredentials, publicationName string) (string, error) {
	verifiers, err := creds.verifiers()
	if err != nil {
		return "", err
	}
	roleSQL := pgroles.PinnedSearchPath + pgroles.SquatGuardSQL() +
		BuildProjectRoleSQL(verifiers.auth, verifiers.app, verifiers.watcher, spec.databaseName, publicationName) +
		BuildSchedulerRoleSQL(verifiers.scheduler, spec.databaseName) +
		realtimeIdentitySQL(publicationName) +
		pgroles.CustomerRoleSQL(spec.adminUsername) +
		pgroles.OwnerAccessSQL(spec.adminUsername) +
		readerSQL(spec.adminUsername, verifiers.reader) +
		runtimeSQL(spec.adminUsername, verifiers.runtime)
	if spec.resetPasswords {
		targets, err := roleVerifiers(resetTargets(spec, creds))
		if err != nil {
			return "", err
		}
		roleSQL += BuildProjectRoleResetSQL(targets)
	}
	if spec.restored {
		roleSQL += endUserSessionsRevokeSQL + pgroles.PreviewReaderPurgeAllSQL()
	}
	return roleSQL, nil
}

// projectRoleVerifiers are the platform roles' passwords as SCRAM verifiers.
type projectRoleVerifiers struct {
	auth, app, watcher, scheduler, reader, runtime string
}

// verifiers hashes the credentials. A role with no password has no verifier:
// an empty reader password means the project has no reader.
func (c projectRoleCredentials) verifiers() (projectRoleVerifiers, error) {
	var verifiers projectRoleVerifiers
	for _, role := range []struct {
		password string
		verifier *string
	}{
		{c.authPassword, &verifiers.auth}, {c.appPassword, &verifiers.app}, {c.watcherPassword, &verifiers.watcher},
		{c.schedulerPassword, &verifiers.scheduler}, {c.readerPassword, &verifiers.reader},
		{c.runtimePassword, &verifiers.runtime},
	} {
		if role.password == "" {
			continue
		}
		verifier, err := newScramVerifier(role.password)
		if err != nil {
			return projectRoleVerifiers{}, fmt.Errorf("hash a platform role's password: %w", err)
		}
		*role.verifier = verifier
	}
	return verifiers, nil
}

// resetTargets lists the roles whose password must be forced to the value the
// platform just filed in vault.
func resetTargets(spec projectRoleSpec, creds projectRoleCredentials) []RolePassword {
	targets := []RolePassword{
		{Role: roleAuthAdmin, Password: creds.authPassword},
		{Role: roleApp, Password: creds.appPassword},
		{Role: roleWatcher, Password: creds.watcherPassword},
		{Role: roleScheduler, Password: creds.schedulerPassword},
	}
	if creds.readerPassword != "" {
		targets = append(targets, RolePassword{Role: roleReader, Password: creds.readerPassword})
	}
	if creds.runtimePassword != "" {
		targets = append(targets, RolePassword{Role: roleRuntime, Password: creds.runtimePassword})
	}
	if spec.resetAdmin {
		targets = append(targets, RolePassword{Role: spec.adminUsername, Password: spec.adminPassword})
	}
	return targets
}

// readerSQL creates the SELECT-only login when the project has one, and
// otherwise locks one a restored copy brought.
func readerSQL(owner, verifier string) string {
	if verifier == "" {
		return pgroles.ReaderLockSQL()
	}
	return pgroles.ReaderRoleSQL(owner, verifier)
}

// runtimeSQL creates the login apps and functions use when the project has
// one, and otherwise locks one a restored copy brought. It follows the
// reader's SQL, whose login it shares new tables with.
func runtimeSQL(owner, verifier string) string {
	if verifier == "" {
		return pgroles.RuntimeLockSQL()
	}
	return pgroles.RuntimeRoleSQL(owner, verifier)
}

// assertNoStoredCredentials refuses to register a project whose vault prefix
// already holds credentials. Registration only ever runs for a project being
// brought into existence, so entries under its id belong to a different
// project that happens to share the id — writing there would hand that
// project's clients the new database's credentials (EXC-415).
func (s *ProvisioningService) assertNoStoredCredentials(projectID string) error {
	existing, err := s.vault.List(vaultCredentialPrefix(projectID))
	if err != nil {
		return fmt.Errorf("list existing credentials: %w", err)
	}
	if len(existing) > 0 {
		return ErrProjectCredentialsExist
	}
	return nil
}

// specCredentialRecord is one role's connection details as vault files them.
func specCredentialRecord(spec projectRoleSpec, username, password string) map[string]string {
	return map[string]string{
		"host":     spec.host,
		"port":     strconv.Itoa(spec.port),
		"database": spec.databaseName,
		"username": username,
		"password": password,
	}
}

// putCredentialRecord writes one role's record to vault and registers its
// deletion as a compensation.
func (s *ProvisioningService) putCredentialRecord(projectID, role string, record map[string]string, pc *provisioner.ProvisionContext) error {
	path := vaultCredentialPath(projectID, role)
	if err := s.vault.Put(path, record); err != nil {
		return fmt.Errorf("vault put %s: %w", role, err)
	}
	pc.RegisterCleanup("delete vault "+path, func(context.Context) error {
		return s.vault.Delete(path)
	})
	return nil
}

// deployWatcher starts the per-project CDC watcher now that cdc_watcher
// exists: a chart on Kubernetes, a container on a single host (EXC-612). The
// start itself is best-effort — a project without realtime still works — but
// minting a Kubernetes watcher's NATS bus identity is not: a watcher started
// without one has no scoped credential (EXC-324), so that
// failure fails registration instead of deploying a broken watcher.
func (s *ProvisioningService) deployWatcher(ctx context.Context, spec projectRoleSpec, pc *provisioner.ProvisionContext, watcherCert tenantcert.Material, watcherPassword string) error {
	if s.factory == nil {
		return nil
	}
	pgProv, ok := s.factory.Get(domain.PostgreSQL)
	if !ok {
		return nil
	}
	switch pg := pgProv.(type) {
	case *provisioner.PostgreSQLProvisioner:
		return s.deployClusterWatcher(ctx, pg, spec, pc, watcherCert)
	case *provisioner.DockerPostgreSQLProvisioner:
		if spec.documentDB {
			s.startSingleHostDocumentWatcher(ctx, pg, spec.projectID, spec.namespace, spec.host, spec.port, watcherPassword)
			return nil
		}
		watcherSpec := singleHostWatcherSpec(spec.projectID, spec.host, spec.port, spec.databaseName, watcherPassword)
		if err := pg.DeployWatcher(ctx, watcherSpec); err != nil {
			log.Printf("WARN: watcher deployment for %s: %v", spec.projectID, err)
		}
	}
	return nil
}

func (s *ProvisioningService) deployClusterWatcher(ctx context.Context, pg *provisioner.PostgreSQLProvisioner, spec projectRoleSpec, pc *provisioner.ProvisionContext, watcherCert tenantcert.Material) error {
	// Mint the watcher's bus identity before the pod starts. Rotating here
	// means a re-provision (or restore) invalidates the old pod's credential.
	natsUser, natsPass, err := s.natsCreds.MintTenantWatcher(ctx, spec.projectID)
	if err != nil {
		return pc.Fail(fmt.Errorf("mint watcher nats credential: %w", err))
	}
	watcherSpec := provisioner.WatcherSpec{
		Namespace:    spec.namespace,
		ProjectID:    spec.projectID,
		DBName:       spec.databaseName,
		Username:     roleWatcher,
		NatsUser:     natsUser,
		NatsPassword: natsPass,
		ClientCert:   watcherCert,
	}
	if err := pg.DeployWatcher(ctx, watcherSpec); err != nil {
		log.Printf("WARN: watcher deployment for %s: %v", spec.projectID, err)
	}
	// A new cluster's initdb ran the realtime SQL while the feature was on.
	primary := spec.infra.PostgresPrimaryPod()
	err = s.deployDocumentWatcherIfSetUp(ctx, spec.documentDB, spec.namespace, primary, func() error {
		return pg.DeployDocumentWatcher(ctx, watcherSpec)
	})
	if err != nil {
		log.Printf("WARN: document watcher deployment for %s: %v", spec.projectID, err)
	}
	return nil
}

// startSingleHostDocumentWatcher starts a single host's document watcher
// where the project is set up for it. Best-effort, as the row watcher's start.
func (s *ProvisioningService) startSingleHostDocumentWatcher(ctx context.Context, pg *provisioner.DockerPostgreSQLProvisioner,
	projectID, container, host string, port int, password string) {
	err := s.deployDocumentWatcherIfSetUp(ctx, true, container, container, func() error {
		return pg.DeployDocumentWatcher(ctx, singleHostWatcherSpec(projectID, host, port, config.DocumentDBDatabase, password))
	})
	if err != nil {
		log.Printf("WARN: document watcher deployment for %s: %v", projectID, err)
	}
}

// singleHostWatcherSpec is a single host's watcher login: its database serves
// no TLS, so cdc_watcher logs in with its password over the tenants network.
func singleHostWatcherSpec(projectID, host string, port int, database, password string) provisioner.WatcherSpec {
	return provisioner.WatcherSpec{
		ProjectID: projectID,
		DBName:    database,
		Host:      host,
		Port:      port,
		Username:  roleWatcher,
		Password:  password,
	}
}

// ErrReplicationRestartUnavailable is returned when the platform cannot put
// a resumed project's CDC watcher back. There is no partial answer: a resume
// that silently leaves realtime off is a project that looks healthy and
// publishes nothing.
var ErrReplicationRestartUnavailable = errors.New("replication restart: watcher dependencies not configured")

// HoldForWatcherRestart takes the project's lease for redeploying its watcher
// and reads the project under it, admitting only an ACTIVE one: a pause that
// holds the lease, or has since finished, must not find a watcher put back.
func (s *ProvisioningService) HoldForWatcherRestart(ctx context.Context, projectID string) (*domain.DatabaseInstance, func(), error) {
	return s.holdProject(ctx, projectID, OperationWatcherRestart, requireActive)
}

// RestartReplication reinstalls a project's CDC watcher. A pause removes it
// so its replication session stops holding the database's shutdown open
// (EXC-363); a resume puts it back, and only after the primary is serving —
// the pause service calls this once the provisioner reports the workload up.
func (s *ProvisioningService) RestartReplication(ctx context.Context, inst *domain.DatabaseInstance) error {
	if inst == nil {
		return ErrProjectRegistrationInvalid
	}
	if inst.DBType == domain.MySQL {
		// No CDC watcher runs for MySQL yet (ADR 0041 phase 2).
		return nil
	}
	if inst.DeploymentMode == domain.ModeDocker {
		return s.restartSingleHostWatcher(ctx, inst)
	}
	pg, err := s.postgresProvisioner()
	if err != nil {
		return err
	}
	if s.vault == nil || s.natsCreds == nil {
		return ErrReplicationRestartUnavailable
	}
	creds, err := s.vault.Get(fmt.Sprintf("projects/%s/credentials/%s", inst.ProjectID, roleWatcher))
	if err != nil {
		return fmt.Errorf("read %s credentials: %w", roleWatcher, err)
	}
	watcherCert, err := tenantcert.FromRecord(creds)
	if err != nil {
		return fmt.Errorf("%s: %w", roleWatcher, err)
	}
	natsUser, natsPass, err := s.natsCreds.MintTenantWatcher(ctx, inst.ProjectID)
	if err != nil {
		return fmt.Errorf("mint watcher nats credential: %w", err)
	}
	watcherSpec := provisioner.WatcherSpec{
		Namespace:    inst.Namespace,
		ProjectID:    inst.ProjectID,
		DBName:       inst.DatabaseName,
		Username:     roleWatcher,
		NatsUser:     natsUser,
		NatsPassword: natsPass,
		ClientCert:   watcherCert,
	}
	if err := pg.DeployWatcher(ctx, watcherSpec); err != nil {
		return err
	}
	return s.restartClusterDocumentWatcher(ctx, pg, inst, watcherSpec)
}

// restartClusterDocumentWatcher puts a set-up DocumentDB project's document
// watcher back with the row watcher's spec, on the cluster's current primary.
func (s *ProvisioningService) restartClusterDocumentWatcher(ctx context.Context, pg *provisioner.PostgreSQLProvisioner,
	inst *domain.DatabaseInstance, watcherSpec provisioner.WatcherSpec) error {
	if !inst.DocumentDB || !s.documentDBRealtimeOn(ctx) {
		return nil
	}
	primary, err := s.currentPrimary(ctx, inst)
	if err != nil {
		return err
	}
	return s.deployDocumentWatcherIfSetUp(ctx, true, inst.Namespace, primary, func() error {
		return pg.DeployDocumentWatcher(ctx, watcherSpec)
	})
}

// restartSingleHostWatcher recreates a single host's watcher from the login
// vault filed for it; a DocumentDB project runs none (EXC-612).
func (s *ProvisioningService) restartSingleHostWatcher(ctx context.Context, inst *domain.DatabaseInstance) error {
	if inst.DocumentDB {
		return s.restartSingleHostDocumentWatcher(ctx, inst)
	}
	pg, err := s.singleHostProvisioner()
	if err != nil {
		return err
	}
	if s.vault == nil {
		return ErrReplicationRestartUnavailable
	}
	creds, err := s.vault.Get(vaultCredentialPath(inst.ProjectID, roleWatcher))
	if err != nil {
		return fmt.Errorf("read %s credentials: %w", roleWatcher, err)
	}
	port := 5432
	if inst.Port != nil {
		port = *inst.Port
	}
	return pg.DeployWatcher(ctx, singleHostWatcherSpec(inst.ProjectID, inst.Host, port, inst.DatabaseName, creds["password"]))
}

// singleHostProvisioner resolves the Docker provisioner a single host's watcher runs through.
func (s *ProvisioningService) singleHostProvisioner() (*provisioner.DockerPostgreSQLProvisioner, error) {
	if s.factory == nil {
		return nil, ErrReplicationRestartUnavailable
	}
	prov, ok := s.factory.Get(domain.PostgreSQL)
	if !ok {
		return nil, ErrReplicationRestartUnavailable
	}
	pg, ok := prov.(*provisioner.DockerPostgreSQLProvisioner)
	if !ok {
		return nil, ErrReplicationRestartUnavailable
	}
	return pg, nil
}

// postgresProvisioner resolves the CNPG provisioner the watcher chart is
// installed through.
func (s *ProvisioningService) postgresProvisioner() (*provisioner.PostgreSQLProvisioner, error) {
	if s.factory == nil {
		return nil, ErrReplicationRestartUnavailable
	}
	prov, ok := s.factory.Get(domain.PostgreSQL)
	if !ok {
		return nil, ErrReplicationRestartUnavailable
	}
	pg, ok := prov.(*provisioner.PostgreSQLProvisioner)
	if !ok {
		return nil, ErrReplicationRestartUnavailable
	}
	return pg, nil
}

// restartSingleHostDocumentWatcher recreates a set-up DocumentDB project's
// document watcher from the login vault filed for cdc_watcher.
func (s *ProvisioningService) restartSingleHostDocumentWatcher(ctx context.Context, inst *domain.DatabaseInstance) error {
	if !s.documentDBRealtimeOn(ctx) {
		return nil
	}
	pg, err := s.singleHostProvisioner()
	if err != nil {
		return err
	}
	if s.vault == nil {
		return ErrReplicationRestartUnavailable
	}
	creds, err := s.vault.Get(vaultCredentialPath(inst.ProjectID, roleWatcher))
	if err != nil {
		return fmt.Errorf("read %s credentials: %w", roleWatcher, err)
	}
	port := 5432
	if inst.Port != nil {
		port = *inst.Port
	}
	return s.deployDocumentWatcherIfSetUp(ctx, true, inst.Namespace, inst.Namespace, func() error {
		return pg.DeployDocumentWatcher(ctx, singleHostWatcherSpec(inst.ProjectID, inst.Host, port, config.DocumentDBDatabase, creds["password"]))
	})
}
