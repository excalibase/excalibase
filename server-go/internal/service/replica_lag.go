package service

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// replicaLagTimeout bounds all questions of one lag read, so a replica that does not answer cannot stall a list.
const replicaLagTimeout = 5 * time.Second

// replicaLagSQL reads, on the replica, what the source has sent against what the replica has applied. The row of
// pg_stat_wal_receiver is missing while the replica is not receiving. The three columns are split by "|".
const replicaLagSQL = `SELECT COALESCE(pg_wal_lsn_diff(r.latest_end_lsn, pg_last_wal_replay_lsn()), 0)::bigint, ` +
	`COALESCE(EXTRACT(EPOCH FROM (now() - pg_last_xact_replay_timestamp())), 0)::float8, r.status ` +
	`FROM pg_stat_wal_receiver r`

// ReplicaLag reads a running replica's lag through its own database. A replica that is not running, or whose
// database cannot be asked, has none to give, and the error says why. One that receives costs one question; only one
// that does not is asked what it holds, and its source what it lacks, all within replicaLagTimeout.
func (s *ProvisioningService) ReplicaLag(ctx context.Context, replica *domain.DatabaseInstance) (*domain.ReplicaLag, error) {
	if !replica.IsReadReplica() || replica.Status != string(domain.StatusActive) || s.k8sClient == nil {
		return nil, errors.New("only a running read replica has a lag to read")
	}
	ctx, cancel := context.WithTimeout(ctx, replicaLagTimeout)
	defer cancel()
	out, err := s.queryPrimary(ctx, replica, replicaLagSQL)
	if err != nil {
		return nil, fmt.Errorf("read the replica's lag: %w", err)
	}
	lag, err := parseReplicaLag(out)
	if err != nil {
		return nil, err
	}
	if !lag.Streaming {
		return s.cutOffLag(ctx, replica)
	}
	lag.State = domain.ReplicaReceiving
	return lag, nil
}

// parseReplicaLag reads the row of replicaLagSQL; no row means the replica is not receiving.
func parseReplicaLag(out string) (*domain.ReplicaLag, error) {
	if out == "" {
		return &domain.ReplicaLag{}, nil
	}
	fields := strings.Split(out, "|")
	if len(fields) != 3 {
		return nil, fmt.Errorf("the lag query answered %d fields, not 3", len(fields))
	}
	bytes, err := strconv.ParseInt(strings.TrimSpace(fields[0]), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("read the lag in bytes: %w", err)
	}
	seconds, err := strconv.ParseFloat(strings.TrimSpace(fields[1]), 64)
	if err != nil {
		return nil, fmt.Errorf("read the lag in seconds: %w", err)
	}
	bytes, seconds = max(bytes, 0), max(seconds, 0)
	if bytes == 0 {
		seconds = 0
	}
	return &domain.ReplicaLag{Streaming: strings.TrimSpace(fields[2]) == "streaming", Bytes: &bytes, Seconds: &seconds}, nil
}
