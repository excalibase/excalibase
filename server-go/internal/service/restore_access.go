package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/pgroles"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1292: API keys are recorded in the project's own database, so a restore takes their revokes back to its
// point in time. The platform's record is applied to the restored database before the project opens.

// KeyRevocations is the platform's record of revoked API keys.
type KeyRevocations interface {
	// APIKeyRevocations is every revoke on record for the project, one per key with its latest time, and the
	// highest key number the platform has seen there.
	APIKeyRevocations(ctx context.Context, projectID string) ([]domain.RevokedAPIKey, int64, error)
	// StampRevokedAPIKey refuses a key's tokens to a time, keeping row.RevokedAt as the time of its revoke.
	StampRevokedAPIKey(ctx context.Context, row domain.RevokedAPIKey, refusedTo time.Time) error
}

var errNoKeyRevocations = errors.New("the record of revoked API keys is not configured")

// revokedLinePrefix starts a line naming a key the batch revoked.
const revokedLinePrefix = "revoked:"

type keyRevocationsHolder struct {
	keyRevocations atomic.Pointer[KeyRevocations]
	// readAhead is each held restore's record, by project, read before its database was replaced.
	readAhead sync.Map
}

// SetKeyRevocations wires the record a restore applies. A restore fails without it.
func (s *ProvisioningService) SetKeyRevocations(source KeyRevocations) {
	if source == nil {
		s.keyRevocations.Store(nil)
		return
	}
	s.keyRevocations.Store(&source)
}

// ReapplyAccess puts what the platform holds about access back on a restored database: the filed passwords, the
// revoked API keys and the Mongo users. It also makes the helper database the backup may lack (EXC-1371). See
// InPlaceProjects.
func (s *ProvisioningService) ReapplyAccess(ctx context.Context, inst *domain.DatabaseInstance) error {
	passwords := s.ReapplyCredentials(ctx, inst)
	if passwords != nil && !errors.Is(passwords, ErrPreviewLoginPurge) {
		return passwords
	}
	s.restoreHelperDatabase(ctx, inst)
	if err := s.reapplyKeyRevokes(ctx, inst); err != nil {
		return fmt.Errorf("apply the revoked API keys: %w", err)
	}
	if err := s.reapplyMongoUsers(ctx, inst); err != nil {
		return fmt.Errorf("apply the Mongo users on record: %w", err)
	}
	return passwords
}

// EndAppSignIns ends the sign-ins a restored database brought back. See InPlaceProjects.
func (s *ProvisioningService) EndAppSignIns(ctx context.Context, inst *domain.DatabaseInstance) error {
	if inst.DBType == domain.MySQL {
		mysql, err := s.mysqlServerOf()
		if err != nil {
			return err
		}
		_, err = mysql.RunAccessSQL(ctx, inst.Namespace, inst.ProjectID, provisioner.MySQLEndUserSignInsEndSQL)
		return err
	}
	_, err := s.postgresAccessBatch(ctx, inst, postgresEndSignInsSQL())
	return err
}

// postgresEndSignInsSQL is the batch of EndAppSignIns. Triggers stay off: the batch is a superuser's.
func postgresEndSignInsSQL() string {
	return pgroles.PinnedSearchPath + postgresAccessSessionSQL + endUserSignInsEndSQL
}

// readRecordsAhead reads what a restore applies while the database is still there, so a record that cannot be
// read refuses the restore with nothing touched. The revokes read are kept until the returned release.
func (s *ProvisioningService) readRecordsAhead(ctx context.Context, inst *domain.DatabaseInstance, release func()) (func(), error) {
	projectID := inst.ProjectID
	source := s.keyRevocations.Load()
	err := errNoKeyRevocations
	if source != nil {
		var read keyRevokes
		if read, err = readRevocations(ctx, *source, projectID); err == nil {
			err = s.checkMongoRecords(inst)
		}
		if err == nil {
			s.readAhead.Store(projectID, read)
			return func() { s.readAhead.Delete(projectID); release() }, nil
		}
	}
	release()
	return nil, changedNothingItself(inst.Status, &InPlaceRestoreError{Public: RestoreNotStarted, Cause: err})
}

// revocationsNow is what was read before the database was replaced, with whatever was revoked since. A record
// that stopped answering in between leaves what was read ahead.
func (s *ProvisioningService) revocationsNow(ctx context.Context, source KeyRevocations, projectID string) (keyRevokes, error) {
	now, err := readRevocations(ctx, source, projectID)
	held, ahead := s.readAhead.Load(projectID)
	if !ahead {
		return now, err
	}
	before := held.(keyRevokes)
	if err != nil {
		log.Printf("WARN: restore of %s: applying the revokes read before it, the record stopped answering: %v", projectID, err)
		return before, nil
	}
	listed := make(map[int64]bool, len(now.revoked))
	for _, key := range now.revoked {
		listed[key.KeyID] = true
	}
	for _, key := range before.revoked {
		if !listed[key.KeyID] {
			now.revoked = append(now.revoked, key)
		}
	}
	now.highest = max(now.highest, before.highest)
	return now, nil
}

func readRevocations(ctx context.Context, source KeyRevocations, projectID string) (keyRevokes, error) {
	revoked, highest, err := source.APIKeyRevocations(ctx, projectID)
	if err != nil {
		return keyRevokes{}, fmt.Errorf("read the record of revoked keys: %w", err)
	}
	return keyRevokes{revoked: revoked, highest: highest}, nil
}

// keyRevokes is what one restored database has to be given.
type keyRevokes struct {
	revoked []domain.RevokedAPIKey
	highest int64
	// copiedAt is when a restored copy was made: any key older than the copy is its source's. Zero otherwise.
	copiedAt time.Time
}

func (k keyRevokes) none() bool { return len(k.revoked) == 0 && k.highest == 0 && k.copiedAt.IsZero() }

func (s *ProvisioningService) reapplyKeyRevokes(ctx context.Context, inst *domain.DatabaseInstance) error {
	source := s.keyRevocations.Load()
	if source == nil {
		return errNoKeyRevocations
	}
	wanted, err := s.revocationsNow(ctx, *source, inst.ProjectID)
	if err != nil {
		return err
	}
	if inst.RestoredFromProjectID != "" && inst.CreatedAt != nil {
		wanted.copiedAt = inst.CreatedAt.UTC()
	}
	if wanted.none() {
		return nil
	}
	changed, err := s.applyKeyRevokes(ctx, inst, wanted)
	if err != nil {
		return err
	}
	return refuseTokens(ctx, *source, inst.ProjectID, changed, wanted)
}

// refuseTokens refuses, to now, the tokens of the keys the batch revoked: one made before it ran is refused too.
// The time of each revoke stays, or the next restore would take a later key of the same number for this one.
func refuseTokens(ctx context.Context, record KeyRevocations, projectID string, changed []int64, wanted keyRevokes) error {
	now := time.Now().UTC().Truncate(time.Microsecond)
	for _, keyID := range changed {
		row := domain.RevokedAPIKey{ProjectID: projectID, KeyID: keyID, RevokedAt: wanted.revokedOn(keyID)}
		if err := record.StampRevokedAPIKey(ctx, row, now); err != nil {
			return fmt.Errorf("list key %d: %w", keyID, err)
		}
	}
	return nil
}

// revokedOn is when a key the batch revoked was revoked: its own time on record, or when the copy was made.
func (k keyRevokes) revokedOn(keyID int64) time.Time {
	for _, key := range k.revoked {
		if key.KeyID == keyID {
			return key.RevokedAt
		}
	}
	return k.copiedAt
}

// applyKeyRevokes runs the batch on the project's database and answers the keys it revoked.
func (s *ProvisioningService) applyKeyRevokes(ctx context.Context, inst *domain.DatabaseInstance, wanted keyRevokes) ([]int64, error) {
	var out string
	var err error
	if inst.DBType == domain.MySQL {
		var mysql mysqlServer
		if mysql, err = s.mysqlServerOf(); err != nil {
			return nil, err
		}
		out, err = mysql.RunAccessSQL(ctx, inst.Namespace, inst.ProjectID,
			provisioner.MySQLKeyRevokesSQL(wanted.revoked, wanted.highest, wanted.copiedAt))
	} else {
		out, err = s.postgresAccessBatch(ctx, inst, postgresKeyRevokesSQL(wanted))
	}
	if err != nil {
		return nil, err
	}
	return revokedKeyLines(out)
}

// accessBatchLockLimit replaces the short lock limit of the pinned options, the last one named being the one that
// counts. An error of this batch leaves the project offline, so it waits for a lock: an autovacuum cutting a table
// shorter, or a batch still running for a server that was lost, holds one for a moment. Not without end, so that a
// lock nobody releases ends in an error.
const accessBatchLockLimit = "lock_timeout=5min"

// accessBatchDurable has the batch answer only once what it did is on disk.
const accessBatchDurable = "synchronous_commit=on"

func (s *ProvisioningService) postgresAccessBatch(ctx context.Context, inst *domain.DatabaseInstance, script string) (string, error) {
	// With no name psql would look in another database, find no keys and report success.
	if inst.DatabaseName == "" {
		return "", errors.New("the project has no database name on record")
	}
	onHost := inst.DeploymentMode == domain.ModeDocker && s.dockerClient != nil
	if !onHost && s.k8sClient == nil {
		return "", ErrCredentialRotationUnavailable
	}
	// The database's owner may have attached settings that stop the batch (EXC-1451). It is sent once: a second
	// run would no longer name the keys the first one revoked, and their tokens would stay valid.
	pod := ""
	if !onHost {
		pod = inst.Infra.PostgresPrimaryPod()
	}
	version := probeServerVersionNum(ctx, s.roleSQLExecer(inst.Namespace, pod), inst.DatabaseName)
	connection := conninfoWith(inst.DatabaseName, version, []string{accessBatchLockLimit, accessBatchDurable})
	psql := []string{"psql", "-U", defaultPostgresSuperuser, "-d", connection, "-q", "-t", "-A", "-v", psqlStopOnError, "-f", "-"}
	if onHost {
		return s.containerPsql(ctx, inst.Namespace, psql, script)
	}
	return s.podPsql(ctx, inst.Namespace, pod, psql, script)
}

// postgresAccessSessionSQL lets a batch write to a database left read only, with no trigger running in it.
const postgresAccessSessionSQL = "SET default_transaction_read_only = off;\nSET session_replication_role = replica;\n"

// postgresKeyRevokesSQL revokes the keys on record that the database holds as live, and moves the key counter
// past every number seen, so a new key never takes a revoked one's. Triggers stay off: the batch is a superuser's.
func postgresKeyRevokesSQL(wanted keyRevokes) string {
	var sql strings.Builder
	sql.WriteString(pgroles.PinnedSearchPath)
	sql.WriteString(postgresAccessSessionSQL)
	sql.WriteString("SELECT to_regclass('auth.api_keys') IS NOT NULL AS has_keys \\gset\n\\if :has_keys\n")
	if len(wanted.revoked) > 0 {
		rows := make([]string, 0, len(wanted.revoked))
		for _, key := range wanted.revoked {
			rows = append(rows, "("+strconv.FormatInt(key.KeyID, 10)+"::bigint, "+timestamptz(key.RevokedAt)+")")
		}
		// The time condition spares a later key that was given the same number; the margin is for two clocks.
		fmt.Fprintf(&sql, "WITH put AS (UPDATE auth.api_keys k SET revoked_at = r.at FROM (VALUES %s) AS r(id, at)\n"+
			"WHERE k.id = r.id AND k.revoked_at IS NULL AND k.created_at <= r.at + interval '30 seconds' RETURNING k.id)\n"+
			"SELECT '%s' || id FROM put;\n", strings.Join(rows, ", "), revokedLinePrefix)
	}
	if !wanted.copiedAt.IsZero() {
		fmt.Fprintf(&sql, "WITH put AS (UPDATE auth.api_keys SET revoked_at = now() WHERE revoked_at IS NULL AND created_at < %s RETURNING id)\n"+
			"SELECT '%s' || id FROM put;\n", timestamptz(wanted.copiedAt), revokedLinePrefix)
	}
	if wanted.highest > 0 {
		fmt.Fprintf(&sql, "SELECT setval('auth.api_keys_id_seq', GREATEST(%d, (SELECT last_value FROM auth.api_keys_id_seq)));\n", wanted.highest)
	}
	sql.WriteString("\\endif\n")
	return sql.String()
}

func timestamptz(at time.Time) string {
	return "'" + at.UTC().Format(time.RFC3339Nano) + "'::timestamptz"
}

func revokedKeyLines(out string) ([]int64, error) {
	var keys []int64
	for _, line := range strings.Split(out, "\n") {
		named, found := strings.CutPrefix(strings.TrimSpace(line), revokedLinePrefix)
		if !found {
			continue
		}
		keyID, err := strconv.ParseInt(named, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("read a revoked key number: %w", err)
		}
		keys = append(keys, keyID)
	}
	return keys, nil
}
