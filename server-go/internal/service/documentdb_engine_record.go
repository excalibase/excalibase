package service

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"log"
	"maps"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

// The vault record the engine reads for a DocumentDB project (EXC-930).
//
// A multi-tenant engine serves a project as a document database when its vault
// record says so: the gateway's address, a Mongo login of the engine's own,
// the CA to verify the gateway with, and the collections the project declares.
// The record is filed beside the project's Postgres logins, never over
// excalibase_app: the platform's own readers still open the Postgres database
// with that. The vault hands the engine this record in place of excalibase_app
// only once the collections are declared (internal/handler/vault.go).
//
// The engine login is a Mongo user of the project's own cluster, like the
// document browser's. DocumentDB grants it documentdb_admin_role (upstream's
// readWriteAnyDatabase plus clusterAdmin). A narrower role was tried on the pinned
// extension (v0.117-0): documentdb_readwrite_role alone is refused on the catalog
// and on every collection's data table, so the engine could neither create a
// collection nor write one, and documentdb_admin_role is the only role that can.
// Isolation between projects is the cluster, not the role: each project has its
// own gateway, CA, certificate and login, and this one reaches no other project.

var (
	// ErrDocumentCAMissing is a gateway whose CA cannot be read or holds no certificate.
	ErrDocumentCAMissing = errors.New("the DocumentDB gateway's CA cannot be read")
	// ErrDocumentCollectionsMissing is a project that has declared no collections.
	ErrDocumentCollectionsMissing = errors.New("the project declares no collections")
	// ErrDocumentHostIsIP is a gateway address that is an IP literal: the engine refuses those, because
	// the driver would check the certificate against a reverse-DNS name. The host must be a DNS name the
	// CA's certificate covers.
	ErrDocumentHostIsIP = errors.New("the gateway host must be a DNS name, not an IP address")
	// ErrDocumentDatabaseName is a project database name the engine would refuse.
	ErrDocumentDatabaseName = errors.New("the project's database name is not one the engine accepts")
)

const (
	documentEngineStep = "create document engine login"
	// documentDatabasePattern is the engine's own check of a record's database.
	documentDatabaseMax = 63
)

var documentDatabasePattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,` + strconv.Itoa(documentDatabaseMax) + `}$`)

// DocumentRecordOutcome is what a sync did to one project's record.
type DocumentRecordOutcome string

const (
	DocumentRecordCreated   DocumentRecordOutcome = "created"
	DocumentRecordUpdated   DocumentRecordOutcome = "updated"
	DocumentRecordUnchanged DocumentRecordOutcome = "unchanged"
)

func documentRecordVaultPath(projectID string) string {
	return vaultCredentialPath(projectID, domain.DocumentRecordCredential)
}

// documentTarget is where the engine reaches a project's gateway and what it
// verifies it with.
type documentTarget struct {
	host, port, database, ca string
}

// documentRecordProjectBudget bounds one project's sync, which holds its lease: it covers the
// peer-line wait of a Kubernetes cluster and no more.
const documentRecordProjectBudget = 3 * time.Minute

// recordBudget is the time one project's record work may take.
func (s *ProvisioningService) recordBudget() time.Duration {
	if s.documentRecordBudget > 0 {
		return s.documentRecordBudget
	}
	return documentRecordProjectBudget
}

const undoDeadline = 30 * time.Second

// fileDocumentEngineRecord is the registration step of a new DocumentDB
// project: the engine's login and its record, with the collections the project
// has declared (none for a project that has just been created). Off, nothing
// is made. A failure is logged, not returned.
func (s *ProvisioningService) fileDocumentEngineRecord(ctx context.Context, inst *domain.DatabaseInstance, primary string, pc *provisioner.ProvisionContext) error {
	pc.SetStep(documentEngineStep)
	// The record matters once collections are declared, and the sync makes it then, so a
	// gateway that is not ready at registration never fails the project.
	target, err := s.documentTarget(ctx, inst)
	if err == nil {
		err = s.createDocumentRecord(ctx, inst, primary, target, s.declaredCollectionsOrNone(inst.ProjectID))
	}
	if err != nil {
		log.Printf("WARN: engine record of %s not made at registration, the sync will retry: %v", inst.ProjectID, err)
		return nil
	}
	path := documentRecordVaultPath(inst.ProjectID)
	pc.RegisterCleanup("delete vault "+path, func(context.Context) error {
		return s.vault.Delete(path)
	})
	return nil
}

// createDocumentRecord makes the engine's login with a fresh password and
// files the record. A login that cannot be filed is taken back, so no login
// exists that nothing records.
func (s *ProvisioningService) createDocumentRecord(ctx context.Context, inst *domain.DatabaseInstance, primary string, target documentTarget, collections string) error {
	password := newMongoPassword()
	verifier, err := newScramVerifier(password)
	if err != nil {
		return err
	}
	login := domain.DocumentEngineLogin
	statement := dropMongoUserSQL(login) + createMongoUserSQL(login, verifier, MongoRoleReadWrite)
	if err := s.execMongoUserSQL(ctx, inst, primary, statement); err != nil {
		return fmt.Errorf("create the engine login in %s: %w", inst.ProjectID, err)
	}
	if err := s.mapMongoUser(ctx, inst, primary, login); err != nil {
		s.undoWithDeadline(ctx, inst, primary, login)
		return fmt.Errorf("map the engine login in %s: %w", inst.ProjectID, err)
	}
	record := documentRecord(target, login, password, collections)
	if err := s.vault.Put(documentRecordVaultPath(inst.ProjectID), record); err != nil {
		s.undoWithDeadline(ctx, inst, primary, login)
		return fmt.Errorf("file the engine record of %s: %w", inst.ProjectID, err)
	}
	return nil
}

// documentRecord is the engine's contract and nothing else: it carries no rule
// and no uri, which the engine refuses.
func documentRecord(target documentTarget, login, password, collections string) map[string]string {
	return map[string]string{
		domain.CredentialEngineKey:      domain.CredentialEngineDocumentDB,
		"host":                          target.host,
		"port":                          target.port,
		recordDatabaseKey:               target.database,
		recordUsernameKey:               login,
		recordPasswordKey:               password,
		domain.CredentialTLSKey:         domain.CredentialTLSRequired,
		domain.CredentialServerCAKey:    target.ca,
		domain.CredentialCollectionsKey: collections,
	}
}

// documentTarget reads where a project's gateway answers and the CA its
// certificate chains to. The host is a name that certificate covers: the
// gateway Service on Kubernetes, the database container on a single host.
func (s *ProvisioningService) documentTarget(ctx context.Context, inst *domain.DatabaseInstance) (documentTarget, error) {
	if !documentDatabasePattern.MatchString(inst.DatabaseName) {
		return documentTarget{}, refusedFor(ErrDocumentDatabaseName, inst.ProjectID)
	}
	target := documentTarget{port: strconv.Itoa(config.DocumentDBGatewayPort), database: inst.DatabaseName}
	var err error
	if inst.DeploymentMode == domain.ModeDocker {
		target.host = provisioner.DatabaseContainerName(inst.ProjectID)
		target.ca, err = s.singleHostGatewayCA(ctx, inst)
	} else {
		target.host = k8s.DocumentDBServiceHost(inst.Infra, inst.Namespace)
		target.ca, err = s.clusterGatewayCA(ctx, inst)
	}
	if err != nil {
		return documentTarget{}, err
	}
	if err := requireDNSName(target.host, inst.ProjectID); err != nil {
		return documentTarget{}, err
	}
	if err := requireCertificate(target.ca, inst.ProjectID); err != nil {
		return documentTarget{}, err
	}
	return target, nil
}

func (s *ProvisioningService) singleHostGatewayCA(ctx context.Context, inst *domain.DatabaseInstance) (string, error) {
	if s.dockerClient == nil {
		return "", fmt.Errorf("%w: project %s has no container engine to ask", ErrDocumentCAMissing, inst.ProjectID)
	}
	pem, err := provisioner.DocumentDBGatewayCA(ctx, s.dockerClient, inst.ProjectID)
	if err != nil {
		return "", refusedFor(ErrDocumentCAMissing, inst.ProjectID)
	}
	return string(pem), nil
}

func (s *ProvisioningService) clusterGatewayCA(ctx context.Context, inst *domain.DatabaseInstance) (string, error) {
	if s.k8sClient == nil {
		return "", fmt.Errorf("%w: project %s has no cluster to ask", ErrDocumentCAMissing, inst.ProjectID)
	}
	if err := provisioner.EnsureDocumentDBService(ctx, s.k8sClient, inst.Namespace, inst.ProjectID, true); err != nil {
		return "", err
	}
	secret, err := s.k8sClient.GetSecret(ctx, inst.Namespace, inst.Infra.PostgresCASecret())
	if err != nil {
		return "", refusedFor(ErrDocumentCAMissing, inst.ProjectID)
	}
	return string(secret["ca.crt"]), nil
}

// refusedFor names the project a refusal is about; the error keeps its identity.
func refusedFor(refusal error, projectID string) error {
	return fmt.Errorf("%w: project %s", refusal, projectID)
}

// documentHostPattern is an RFC 1123 DNS name. Its last label must start with a letter, so no
// spelling of an address passes (dotted, short "127.1", decimal, hex, octal, IPv6), while a
// Kubernetes namespace that starts with a digit (an org UUID) still does.
var documentHostPattern = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.)*[A-Za-z]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

func requireDNSName(host, projectID string) error {
	if net.ParseIP(host) != nil || len(host) > 253 || !documentHostPattern.MatchString(host) {
		return refusedFor(ErrDocumentHostIsIP, projectID)
	}
	return nil
}

func requireCertificate(pem, projectID string) error {
	if !x509.NewCertPool().AppendCertsFromPEM([]byte(pem)) {
		return refusedFor(ErrDocumentCAMissing, projectID)
	}
	return nil
}

// declaredCollectionsOrNone is what the project has declared, or none: a new
// project has declared nothing yet, and an unreadable declaration reads as none
// (it is judged again, loudly, when a record is synced).
func (s *ProvisioningService) declaredCollectionsOrNone(projectID string) string {
	declared, err := s.declaredCollections(projectID)
	if err != nil {
		log.Printf("WARN: declared collections of %s unreadable at registration: %v", projectID, err)
		return domain.NoCollections
	}
	if declared == "" {
		return domain.NoCollections
	}
	return declared
}

// EnsureDocumentEngineRecord brings one DocumentDB project's engine record up
// to date, and is safe to run again. A project that has declared nothing is
// refused before the project lease is taken, so the sync does not lease every
// DocumentDB project every pass. A filed record whose login still works keeps its
// password: the password is set again from the vault, so a database restored to an
// older state or a lost update is repaired without being replaced, and a changed
// CA, host, port or database is written into the record alone. Only a missing
// login or an unusable record makes a new password. It only ever changes this
// project's own login and vault paths.
func (s *ProvisioningService) EnsureDocumentEngineRecord(ctx context.Context, projectID string) (DocumentRecordOutcome, error) {
	if err := s.mongoUsersAvailable(); err != nil {
		return "", err
	}
	if _, err := s.declaredForDocumentProject(projectID); err != nil {
		return "", err
	}
	inst, release, err := s.holdMongoUsers(ctx, projectID)
	if err != nil {
		return "", err
	}
	defer release()
	// Read again under the lease: a declaration filed since the first read is the one to serve.
	declared, err := s.declaredForDocumentProject(projectID)
	if err != nil {
		return "", err
	}

	target, err := s.documentTarget(ctx, inst)
	if err != nil {
		return "", err
	}
	filed, err := s.filedDocumentRecord(projectID)
	if err != nil {
		return "", err
	}
	primary, err := s.currentPrimary(ctx, inst)
	if err != nil {
		return "", err
	}
	if outcome, kept, err := s.refreshFiledRecord(ctx, inst, primary, filed, target, declared); err != nil || kept {
		return outcome, err
	}
	if err := s.createDocumentRecord(ctx, inst, primary, target, declared); err != nil {
		return "", err
	}
	s.announceCredentialRotation(ctx, projectID, domain.DocumentRecordCredential)
	log.Printf("DocumentDB engine record of %s filed", projectID)
	return filingOutcome(filed), nil
}

// declaredForDocumentProject is the project's declared collections, refusing a
// project that is not DocumentDB or has declared none.
func (s *ProvisioningService) declaredForDocumentProject(projectID string) (string, error) {
	inst, err := s.GetInstance(projectID)
	if err != nil {
		return "", err
	}
	if !inst.DocumentDB {
		return "", ErrNotDocumentDBProject
	}
	collections, err := s.declaredCollections(projectID)
	if err != nil {
		return "", err
	}
	if !domain.HasDeclaredCollections(collections) {
		return "", collectionsMissing(projectID)
	}
	return collections, nil
}

// filingOutcome names what filing a record did.
func filingOutcome(previous map[string]string) DocumentRecordOutcome {
	if previous == nil {
		return DocumentRecordCreated
	}
	return DocumentRecordUpdated
}

func (s *ProvisioningService) filedDocumentRecord(projectID string) (map[string]string, error) {
	record, err := s.vault.Get(documentRecordVaultPath(projectID))
	if errors.Is(err, vault.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the engine record of %s: %w", projectID, err)
	}
	return record, nil
}

// reassertEngineLogin sets the filed password on the engine's login and says
// whether the login exists. Only the database saying it is not there counts as
// missing; an exec that failed for any other reason is an error, never a reason
// to replace a working password.
func (s *ProvisioningService) reassertEngineLogin(ctx context.Context, inst *domain.DatabaseInstance, primary, password string) (bool, error) {
	verifier, err := newScramVerifier(password)
	if err != nil {
		return false, err
	}
	err = s.execMongoUserSQL(ctx, inst, primary, rotateMongoUserSQL(domain.DocumentEngineLogin, verifier))
	if err == nil {
		return true, nil
	}
	if strings.Contains(err.Error(), notAMongoUserMessage) {
		return false, nil
	}
	return false, fmt.Errorf("check the engine login of %s: %w", inst.ProjectID, err)
}

// documentRecordUsable is whether a filed record is one this platform made and
// holds a login to keep: what the gateway is now is judged separately.
func documentRecordUsable(record map[string]string) bool {
	return record != nil &&
		record[domain.CredentialEngineKey] == domain.CredentialEngineDocumentDB &&
		record[domain.CredentialTLSKey] == domain.CredentialTLSRequired &&
		record["username"] == domain.DocumentEngineLogin && record["password"] != ""
}

// syncRecord writes what changed into a usable record, keeping its login.
func (s *ProvisioningService) syncRecord(ctx context.Context, projectID string, filed map[string]string, target documentTarget, collections string) (DocumentRecordOutcome, error) {
	// Rebuilt from the contract's keys, so a key the engine refuses never survives a sync.
	updated := documentRecord(target, filed[recordUsernameKey], filed[recordPasswordKey], collections)
	if maps.Equal(updated, filed) {
		return DocumentRecordUnchanged, nil
	}
	err := s.takingAway(ctx, projectID, takesAway(filed[domain.CredentialCollectionsKey], collections), func() error {
		if err := s.vault.Put(documentRecordVaultPath(projectID), updated); err != nil {
			return fmt.Errorf("update the engine record of %s: %w", projectID, err)
		}
		s.announceCredentialRotation(ctx, projectID, domain.DocumentRecordCredential)
		return nil
	})
	if err != nil {
		return "", err
	}
	return DocumentRecordUpdated, nil
}

// DocumentRecordRefused and DocumentRecordSkipped are what a backfill reports
// for a project it did not change.
const (
	DocumentRecordRefused DocumentRecordOutcome = "refused"
	DocumentRecordSkipped DocumentRecordOutcome = "skipped"
)

// DocumentBackfillResult is one project's line of a backfill: never a secret.
type DocumentBackfillResult struct {
	ProjectID string                `json:"projectId"`
	Outcome   DocumentRecordOutcome `json:"outcome"`
	Reason    string                `json:"reason,omitempty"`
}

// BackfillDocumentEngineRecords syncs every ACTIVE DocumentDB project and
// reports each one. A refusal in one project never stops the others, and a
// project that is not a DocumentDB project is not looked at. It is meant to be
// run again.
func (s *ProvisioningService) BackfillDocumentEngineRecords(ctx context.Context) ([]DocumentBackfillResult, error) {
	if s.vault == nil || s.vault.Sealed() {
		return nil, ErrMongoUsersUnavailable
	}
	instances, err := s.store.FindAll()
	if err != nil {
		return nil, fmt.Errorf(listProjectsFailed, err)
	}
	var results []DocumentBackfillResult
	for _, inst := range instances {
		if !inst.DocumentDB {
			continue
		}
		results = append(results, s.backfillOne(ctx, inst))
	}
	slices.SortFunc(results, func(a, b DocumentBackfillResult) int { return strings.Compare(a.ProjectID, b.ProjectID) })
	return results, nil
}

func (s *ProvisioningService) backfillOne(ctx context.Context, inst *domain.DatabaseInstance) DocumentBackfillResult {
	result := DocumentBackfillResult{ProjectID: inst.ProjectID}
	if inst.Status != string(domain.StatusActive) {
		result.Outcome, result.Reason = DocumentRecordSkipped, "project is "+inst.Status
		return result
	}
	if err := s.orgGuard.CheckServingFresh(ctx, inst.ProjectID); errors.Is(err, orgguard.ErrOrgSuspended) {
		result.Outcome, result.Reason = DocumentRecordSkipped, "organisation is suspended"
		return result
	} else if err != nil {
		result.Outcome, result.Reason = DocumentRecordRefused, "standing unavailable: "+err.Error()
		return result
	}
	projectCtx, cancel := context.WithTimeout(ctx, s.recordBudget())
	defer cancel()
	// Before the record: that asks the project's database, and one that hangs uses up all the time.
	if owed := s.payOwedClose(projectCtx, inst.ProjectID); owed != nil {
		s.syncReport("WARN: the close owed by %s is not paid, the next sync tries again: %v", inst.ProjectID, owed)
	}
	outcome, err := s.EnsureDocumentEngineRecord(projectCtx, inst.ProjectID)
	if err != nil {
		result.Outcome, result.Reason = DocumentRecordRefused, err.Error()
		return result
	}
	result.Outcome = outcome
	return result
}

// documentSyncState is what the periodic sync last reported per project, so a
// project that stays refused is reported once, not every pass.
type documentSyncState struct {
	mu      sync.Mutex
	refused map[string]string
}

// noteRefusal is true the first time a project is refused for a reason.
func (st *documentSyncState) noteRefusal(projectID, reason string) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.refused == nil {
		st.refused = map[string]string{}
	}
	if st.refused[projectID] == reason {
		return false
	}
	st.refused[projectID] = reason
	return true
}

func (st *documentSyncState) forget(projectID string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	delete(st.refused, projectID)
}

func (s *ProvisioningService) syncReport(format string, args ...any) {
	if s.syncLog != nil {
		s.syncLog(format, args...)
		return
	}
	log.Printf(format, args...)
}

// StartDocumentRecordSync runs the backfill now and on every tick while this
// replica leads, until the returned cancel is called. It is what gives an
// existing DocumentDB project its engine record once it declares collections,
// and what refreshes a record whose gateway CA or address changed.
func (s *ProvisioningService) StartDocumentRecordSync(ctx context.Context, leader LeaderChecker, every time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			s.syncDocumentRecordsIfLeader(ctx, leader)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return cancel
}

func (s *ProvisioningService) syncDocumentRecordsIfLeader(ctx context.Context, leader LeaderChecker) {
	leads, err := leader.IsLeader(ctx)
	if err != nil {
		s.syncReport("ERROR: DocumentDB engine record sync: leadership check: %v", err)
		return
	}
	if !leads {
		return
	}
	results, err := s.BackfillDocumentEngineRecords(ctx)
	if err != nil {
		s.syncReport("ERROR: DocumentDB engine record sync: %v", err)
		return
	}
	for _, result := range results {
		s.reportSyncResult(result)
	}
}

func (s *ProvisioningService) reportSyncResult(result DocumentBackfillResult) {
	switch result.Outcome {
	case DocumentRecordRefused:
		if s.documentSync.noteRefusal(result.ProjectID, result.Reason) {
			s.syncReport("INFO: DocumentDB engine record of %s refused: %s", result.ProjectID, result.Reason)
		}
	case DocumentRecordCreated, DocumentRecordUpdated:
		s.documentSync.forget(result.ProjectID)
		s.syncReport("INFO: DocumentDB engine record of %s %s", result.ProjectID, result.Outcome)
	default:
		s.documentSync.forget(result.ProjectID)
	}
}

// undoWithDeadline takes a login back even when the request is gone, but not
// forever: the project lease is held while it runs.
func (s *ProvisioningService) undoWithDeadline(ctx context.Context, inst *domain.DatabaseInstance, primary, login string) {
	undoCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), undoDeadline)
	defer cancel()
	s.undoMongoUser(undoCtx, inst, primary, login)
}

const (
	recordDatabaseKey  = "database"
	recordUsernameKey  = "username"
	recordPasswordKey  = "password"
	listProjectsFailed = "list projects: %w"
)

func collectionsMissing(projectID string) error {
	return fmt.Errorf("%w (project %s)", ErrDocumentCollectionsMissing, projectID)
}

// refreshFiledRecord keeps a usable record whose login is still there: it sets the
// filed password and the peer line again and writes what changed. kept is false when
// there is nothing to keep and a new login is to be made.
func (s *ProvisioningService) refreshFiledRecord(ctx context.Context, inst *domain.DatabaseInstance, primary string, filed map[string]string, target documentTarget, collections string) (DocumentRecordOutcome, bool, error) {
	if !documentRecordUsable(filed) {
		return "", false, nil
	}
	present, err := s.reassertEngineLogin(ctx, inst, primary, filed[recordPasswordKey])
	if err != nil || !present {
		return "", false, err
	}
	if err := s.setMongoUserPeerLine(ctx, inst, domain.DocumentEngineLogin, true); err != nil {
		return "", false, fmt.Errorf("map the engine login in %s: %w", inst.ProjectID, err)
	}
	outcome, err := s.syncRecord(ctx, inst.ProjectID, filed, target, collections)
	return outcome, true, err
}
