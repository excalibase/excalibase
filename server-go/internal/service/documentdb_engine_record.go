package service

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"log"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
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
// document browser's. DocumentDB grants it documentdb_admin_role, upstream's
// readWriteAnyDatabase, because that is the only read-write role the pinned
// gateway has; isolation between projects is the cluster: each project has its
// own gateway, CA, certificate and login, and this one reaches no other.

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

func (s *ProvisioningService) documentEngineOn() bool {
	return features.Enabled(context.Background(), s.flags, features.DocumentDBEngine)
}

// documentTarget is where the engine reaches a project's gateway and what it
// verifies it with.
type documentTarget struct {
	host, port, database, ca string
}

// fileDocumentEngineRecord is the registration step of a new DocumentDB
// project: the engine's login and its record, with the collections the project
// has declared (none for a project that has just been created). Off, nothing
// is made.
func (s *ProvisioningService) fileDocumentEngineRecord(ctx context.Context, inst *domain.DatabaseInstance, primary string, pc *provisioner.ProvisionContext) error {
	if !s.documentEngineOn() {
		return nil
	}
	pc.SetStep(documentEngineStep)
	target, err := s.documentTarget(ctx, inst)
	if err != nil {
		return pc.Fail(err)
	}
	if err := s.createDocumentRecord(ctx, inst, primary, target, s.declaredCollectionsOrNone(inst.ProjectID)); err != nil {
		return pc.Fail(err)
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
	password := generatePassword(mongoUserPasswordLength)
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
		s.undoMongoUser(ctx, inst, primary, login)
		return fmt.Errorf("map the engine login in %s: %w", inst.ProjectID, err)
	}
	record := documentRecord(target, login, password, collections)
	if err := s.vault.Put(documentRecordVaultPath(inst.ProjectID), record); err != nil {
		s.undoMongoUser(ctx, inst, primary, login)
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
		"database":                      target.database,
		"username":                      login,
		"password":                      password,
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
		target.host = k8s.DocumentDBServiceHost(inst.ProjectID, inst.Namespace)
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
	secret, err := s.k8sClient.GetSecret(ctx, inst.Namespace, inst.ProjectID+postgresClusterSuffix+"-ca")
	if err != nil {
		return "", refusedFor(ErrDocumentCAMissing, inst.ProjectID)
	}
	return string(secret["ca.crt"]), nil
}

// refusedFor names the project a refusal is about; the error keeps its identity.
func refusedFor(refusal error, projectID string) error {
	return fmt.Errorf("%w: project %s", refusal, projectID)
}

func requireDNSName(host, projectID string) error {
	if net.ParseIP(host) != nil {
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
// to date, and is safe to run again: a record that is complete and agrees with
// the gateway as it is now is left alone, down to the password. It refuses a
// project that has declared no collections or whose gateway CA cannot be read
// before it touches anything, and it only ever changes this project's own
// login and vault paths.
func (s *ProvisioningService) EnsureDocumentEngineRecord(ctx context.Context, projectID string) (DocumentRecordOutcome, error) {
	inst, release, err := s.holdMongoUsers(ctx, projectID)
	if err != nil {
		return "", err
	}
	defer release()

	collections, err := s.declaredCollections(projectID)
	if err != nil {
		return "", err
	}
	if !domain.HasDeclaredCollections(collections) {
		return "", fmt.Errorf("%w: %s", ErrDocumentCollectionsMissing, projectID)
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
	if filed != nil && documentRecordMatches(filed, target) {
		present, err := s.engineLoginPresent(ctx, inst, primary)
		if err != nil {
			return "", err
		}
		if present {
			return s.syncCollections(projectID, filed, collections)
		}
	}
	if err := s.createDocumentRecord(ctx, inst, primary, target, collections); err != nil {
		return "", err
	}
	log.Printf("DocumentDB engine record of %s filed", projectID)
	return filingOutcome(filed), nil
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

// engineLoginPresent is whether the project's database still holds the engine's
// login: a database restored in place from a backup older than the login does not.
// Only the database saying so counts; an exec that failed for any other reason is
// an error, never a reason to replace a working password.
func (s *ProvisioningService) engineLoginPresent(ctx context.Context, inst *domain.DatabaseInstance, primary string) (bool, error) {
	err := s.execMongoUserSQL(ctx, inst, primary, mongoUserBlock(domain.DocumentEngineLogin, notAMongoUserGuard))
	if err == nil {
		return true, nil
	}
	if strings.Contains(err.Error(), notAMongoUserMessage) {
		return false, nil
	}
	return false, fmt.Errorf("check the engine login of %s: %w", inst.ProjectID, err)
}

// documentRecordMatches is whether a filed record still names the gateway as
// it is now and holds a login to it.
func documentRecordMatches(record map[string]string, target documentTarget) bool {
	return record[domain.CredentialEngineKey] == domain.CredentialEngineDocumentDB &&
		record[domain.CredentialTLSKey] == domain.CredentialTLSRequired &&
		record["host"] == target.host && record["port"] == target.port && record["database"] == target.database &&
		record[domain.CredentialServerCAKey] == target.ca &&
		record["username"] == domain.DocumentEngineLogin && record["password"] != ""
}

func (s *ProvisioningService) syncCollections(projectID string, filed map[string]string, collections string) (DocumentRecordOutcome, error) {
	if filed[domain.CredentialCollectionsKey] == collections {
		return DocumentRecordUnchanged, nil
	}
	if err := s.putCollectionsInRecord(projectID, collections); err != nil {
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
		return nil, fmt.Errorf("list projects: %w", err)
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
	outcome, err := s.EnsureDocumentEngineRecord(ctx, inst.ProjectID)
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
	if !s.documentEngineOn() {
		return
	}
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
