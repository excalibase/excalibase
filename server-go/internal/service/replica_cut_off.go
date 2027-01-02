package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// replicaHeldSQL reads, on a replica that receives nothing, the position it has received and replayed up to, and when
// the source made the last change it holds. The position is empty until the replica has asked a source for WAL: one
// that was just started still replays its own files, and where it stands then says nothing of what it lacks.
const replicaHeldSQL = `SELECT CASE WHEN pg_last_wal_receive_lsn() IS NOT NULL THEN GREATEST(pg_last_wal_receive_lsn(), pg_last_wal_replay_lsn()) END, ` +
	`EXTRACT(EPOCH FROM pg_last_xact_replay_timestamp())`

// sourceKeepsSQL reads, on the source, the bytes it wrote after position %[1]s, and whether it still has the WAL file
// that holds the position: whether its oldest file is not newer than that one. Files are compared without their
// timeline, so a source that failed over is asked rightly, and the file is not looked for by its name, because at the
// edge of a file the next one may not exist yet. A server that is no primary answers an error.
const sourceKeepsSQL = `SELECT pg_wal_lsn_diff(pg_current_wal_lsn(), '%[1]s')::bigint, ` +
	`(SELECT min(right(name, 16) COLLATE "C") FROM pg_ls_waldir() WHERE name ~ '^[0-9A-F]{24}$') <= ` +
	`(SELECT upper(lpad(to_hex(div(p, 4294967296)::bigint), 8, '0') || lpad(to_hex(div(mod(p, 4294967296), s)::bigint), 8, '0')) COLLATE "C" ` +
	`FROM (SELECT pg_wal_lsn_diff('%[1]s', '0/0') p, (SELECT setting::numeric FROM pg_settings WHERE name = 'wal_segment_size') s) x)`

var errOddWALAnswer = errors.New("the source's answer about its WAL cannot be read")

// cutOffLag is the lag of a replica that receives nothing: what it lacks and until when its data goes. What its
// source does not plainly answer is unknown, never lost: on "lost" a customer deletes the replica.
func (s *ProvisioningService) cutOffLag(ctx context.Context, replica *domain.DatabaseInstance) (*domain.ReplicaLag, error) {
	held, err := s.queryPrimary(ctx, replica, replicaHeldSQL)
	if err != nil {
		return nil, fmt.Errorf("read what the replica holds: %w", err)
	}
	position, lastChange, found := strings.Cut(held, "|")
	if !found || (position != "" && !walPosition.MatchString(position)) {
		return nil, errors.New("the replica named no position it stands at")
	}
	lag := &domain.ReplicaLag{State: domain.ReplicaUnknown, DataUntil: changeTime(lastChange)}
	source, err := foundProject(s.store, replica.SourceProjectID)
	if err != nil {
		log.Printf("read replica %s: its source could not be read: %v", replica.ProjectID, err)
		return lag, nil
	}
	switch {
	case stoppedOnPurpose(source.Status):
		lag.State = domain.ReplicaSourceStopped
	case position != "":
		s.askSource(ctx, source, position, lag)
	}
	return lag, nil
}

// askSource fills in what the source says; without a plain answer the lag stays unknown.
func (s *ProvisioningService) askSource(ctx context.Context, source *domain.DatabaseInstance, position string, lag *domain.ReplicaLag) {
	answer, err := s.queryPrimary(ctx, source, fmt.Sprintf(sourceKeepsSQL, position))
	if err == nil {
		err = judgeCutOff(answer, lag)
	}
	if err != nil {
		log.Printf("read replica of %s: what it lacks is unknown: %v", source.ProjectID, err)
	}
}

// judgeCutOff reads the row of sourceKeepsSQL: the missing bytes, and t while the source keeps what comes next.
func judgeCutOff(answer string, lag *domain.ReplicaLag) error {
	number, kept, _ := strings.Cut(answer, "|")
	missing, err := strconv.ParseInt(number, 10, 64)
	// A replica ahead of its source has another history; that is no distance.
	if err != nil || missing < 0 || (kept != "t" && kept != "f") {
		return errOddWALAnswer
	}
	lag.State, lag.Bytes = domain.ReplicaNotReceiving, &missing
	if missing > 0 && kept == "f" {
		lag.State = domain.ReplicaLost
	}
	return nil
}

// changeTime reads seconds since 1970; nil when the replica named no time.
func changeTime(seconds string) *time.Time {
	value, err := strconv.ParseFloat(seconds, 64)
	if err != nil || value <= 0 {
		return nil
	}
	at := time.Unix(int64(value), 0).UTC()
	return &at
}

// stoppedOnPurpose is a database its owner paused, or that is on its way there or back.
func stoppedOnPurpose(status string) bool {
	switch domain.ProvisioningStage(status) {
	case domain.StatusPausing, domain.StatusPaused, domain.StatusResuming, domain.StatusPendingDeletion:
		return true
	}
	return false
}
