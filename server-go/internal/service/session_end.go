package service

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A changed password does not end the sessions opened with the old one, and
// a replica learns of the change only when it replays it (EXC-675). Rotation
// therefore ends the role's sessions on the primary, then on each replica once
// it has replayed past the change, so no copy keeps one alive.

// replayWaitSeconds bounds how long a replica may take to replay the change.
const replayWaitSeconds = 30

// walPosition is an LSN as pg_current_wal_lsn prints it.
var walPosition = regexp.MustCompile(`^[0-9A-F]{1,8}/[0-9A-F]{1,8}$`)

// sessionPsql runs a script as the superuser in the maintenance database:
// pg_stat_activity covers every database, and the customer cannot set options on this one.
var sessionPsql = []string{"psql", "-X", "-q", "-tA", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", "postgres", "-f", "-"}

// SetFeatures gives the service the dark-feature switches it consults.
func (s *ProvisioningService) SetFeatures(flags features.Flags) {
	s.flags = flags
}

// terminateRoleSessionsSQL ends every session the roles hold, other than the caller's.
func terminateRoleSessionsSQL(roles ...string) string {
	literals := make([]string, len(roles))
	for i, role := range roles {
		literals[i] = sqlTextLiteral(role)
	}
	return fmt.Sprintf("SELECT count(pg_catalog.pg_terminate_backend(pid, %d)) FROM pg_catalog.pg_stat_activity "+
		"WHERE usename IN (%s) AND pid <> pg_catalog.pg_backend_pid();\n", terminateWaitMillis, strings.Join(literals, ", "))
}

// terminateOlderSessionsSQL ends the roles' sessions opened before cutoff only: a session opened after the
// reset holds the new password and is never cut.
func terminateOlderSessionsSQL(cutoff time.Time, roles ...string) string {
	literals := make([]string, len(roles))
	for i, role := range roles {
		literals[i] = sqlTextLiteral(role)
	}
	return fmt.Sprintf("SELECT count(pg_catalog.pg_terminate_backend(pid, %d)) FROM pg_catalog.pg_stat_activity "+
		"WHERE usename IN (%s) AND pid <> pg_catalog.pg_backend_pid() AND backend_start < '%s'::timestamptz;\n",
		terminateWaitMillis, strings.Join(literals, ", "), cutoff.UTC().Format(cutoffLayout))
}

// cutoffLayout is the cutoff as the primary prints and reads it, to the microsecond.
const cutoffLayout = "2006-01-02T15:04:05.000000Z"

// awaitReplaySQL fails unless the standby replays up to position within the bound.
func awaitReplaySQL(position string) string {
	return fmt.Sprintf(`DO $excalibase_await_replay$
BEGIN
  FOR attempt IN 1..%[1]d LOOP
    EXIT WHEN pg_catalog.pg_last_wal_replay_lsn() >= '%[2]s'::pg_lsn;
    PERFORM pg_catalog.pg_sleep(0.5);
  END LOOP;
  IF NOT coalesce(pg_catalog.pg_last_wal_replay_lsn() >= '%[2]s'::pg_lsn, false) THEN
    RAISE EXCEPTION 'the replica has not replayed the password change';
  END IF;
END
$excalibase_await_replay$;
`, replayWaitSeconds*2, position)
}

// endsSessionsOnRotation reports whether a rotation ends the old sessions.
func (s *ProvisioningService) endsSessionsOnRotation(ctx context.Context) bool {
	return true
}

// sessionEndOutcome is what ending the old sessions left undone without it being a failure.
type sessionEndOutcome struct {
	// catchingUp counts copies that were not ready, whose old sessions end once they are (bug 58).
	catchingUp int
}

// endRoleSessions ends the sessions the roles opened with their old passwords,
// on every copy of the project's database. It runs once every password has
// changed and reports each copy it could not clear rather than stopping there.
// A copy that is not ready is no failure: it is queued, and counted in the outcome.
func (s *ProvisioningService) endRoleSessions(ctx context.Context, inst *domain.DatabaseInstance, usernames []string) (sessionEndOutcome, error) {
	if inst.DBType == domain.MySQL {
		mysql, err := s.mysqlServerOf()
		if err != nil {
			return sessionEndOutcome{}, err
		}
		var errs []error
		for _, username := range usernames {
			if err := mysql.EndUserSessions(ctx, inst.Namespace, inst.ProjectID, username); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", username, err))
			}
		}
		return sessionEndOutcome{}, errors.Join(errs...)
	}
	if inst.DeploymentMode == domain.ModeDocker {
		if s.dockerClient == nil {
			return sessionEndOutcome{}, errors.New("no container engine to reach the database")
		}
		_, err := s.dockerClient.ExecInContainerStdin(ctx, inst.Namespace, sessionPsql, terminateRoleSessionsSQL(usernames...))
		return sessionEndOutcome{}, err
	}
	return s.endClusterRoleSessions(ctx, inst, usernames)
}

// endClusterRoleSessions ends the sessions on the primary, reading how far it
// has written and its clock, then on each healthy replica once it has replayed
// that far. A replica CNPG does not report healthy is not waited on: it is
// queued, with the position and the clock, for EndLateSessions.
func (s *ProvisioningService) endClusterRoleSessions(ctx context.Context, inst *domain.DatabaseInstance, usernames []string) (sessionEndOutcome, error) {
	if s.k8sClient == nil {
		return sessionEndOutcome{}, errors.New("no cluster client to reach the database")
	}
	cluster, err := s.k8sClient.GetCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, inst.Infra.PostgresCluster())
	if err != nil {
		return sessionEndOutcome{}, fmt.Errorf(errReadClusterFmt, inst.ProjectID, err)
	}
	primary, _, _ := unstructured.NestedString(cluster.Object, "status", "currentPrimary")
	if primary == "" {
		return sessionEndOutcome{}, fmt.Errorf("cluster of %s reports no primary", inst.ProjectID)
	}
	terminate := terminateRoleSessionsSQL(usernames...)
	out, err := s.k8sClient.ExecInPodStdin(ctx, inst.Namespace, primary, postgresContainer, sessionPsql, terminate+primaryMarkSQL)
	if err != nil {
		return sessionEndOutcome{}, fmt.Errorf("end sessions on %s: %w", primary, err)
	}
	position, resetAt, err := primaryMark(out)
	if err != nil {
		return sessionEndOutcome{}, fmt.Errorf("the primary %s: %w", primary, err)
	}
	healthy, _, _ := unstructured.NestedStringSlice(cluster.Object, "status", "instancesStatus", "healthy")
	instances, _, _ := unstructured.NestedStringSlice(cluster.Object, "status", "instanceNames")
	var outcome sessionEndOutcome
	var errs []error
	for _, pod := range instances {
		if pod == primary {
			continue
		}
		if !slices.Contains(healthy, pod) {
			late := storage.PendingSessionEnd{ProjectID: inst.ProjectID, Pod: pod, Roles: usernames, Position: position, ResetAt: resetAt}
			if err := s.queueLateCopy(ctx, late); err != nil {
				errs = append(errs, fmt.Errorf("replica %s is not ready and its sessions could not be queued: %w", pod, err))
				continue
			}
			outcome.catchingUp++
			continue
		}
		if _, err := s.k8sClient.ExecInPodStdin(ctx, inst.Namespace, pod, postgresContainer, sessionPsql,
			awaitReplaySQL(position)+terminate); err != nil {
			errs = append(errs, fmt.Errorf("end sessions on replica %s: %w", pod, err))
		}
	}
	return outcome, errors.Join(errs...)
}

// primaryMarkSQL reads the primary's clock, then how far it has written, after the sessions ended there.
const primaryMarkSQL = "SELECT to_char(pg_catalog.clock_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"');\n" +
	"SELECT pg_catalog.pg_current_wal_lsn();\n"

// primaryMark reads the write position and the clock out of the primary's answer.
func primaryMark(out string) (string, time.Time, error) {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	position := strings.TrimSpace(lines[len(lines)-1])
	if !walPosition.MatchString(position) {
		return "", time.Time{}, errors.New("reported no write position")
	}
	if len(lines) >= 2 {
		if at, err := time.Parse(cutoffLayout, strings.TrimSpace(lines[len(lines)-2])); err == nil {
			return position, at, nil
		}
	}
	return "", time.Time{}, errors.New("reported no clock")
}

// queueLateCopy leaves a copy's old sessions to EndLateSessions.
func (s *ProvisioningService) queueLateCopy(ctx context.Context, late storage.PendingSessionEnd) error {
	queue, ok := s.store.(storage.PendingSessionEndStore)
	if !ok {
		return errors.New("no store to queue it in")
	}
	return queue.SavePendingSessionEnd(ctx, late)
}

func lastOutputLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}
