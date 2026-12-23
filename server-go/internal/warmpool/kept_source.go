package warmpool

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/logsafe"
)

// KeepReason says why a serverless database must not sleep, or "" (EXC-1164).
type KeepReason func(ctx context.Context, db Database) (string, error)

// KeptSource leaves out of the sleep pass every awake database a rule keeps
// awake, so it is not put to sleep and its idle time starts again when the rule
// no longer holds. A sleeping one stays listed: dropping it would strand it.
type KeptSource struct {
	source  ServerlessSource
	reasons []KeepReason
}

var _ ServerlessSource = (*KeptSource)(nil)

// NewKeptSource returns source with the keep-awake rules applied, in order.
func NewKeptSource(source ServerlessSource, reasons ...KeepReason) (*KeptSource, error) {
	if source == nil || len(reasons) == 0 {
		return nil, errors.New("warmpool: the keep-awake rules need a source and at least one rule")
	}
	return &KeptSource{source: source, reasons: reasons}, nil
}

// Serverless lists the databases that may sleep or already do. One whose rules
// cannot be read is skipped: it keeps its route and is not slept.
func (k *KeptSource) Serverless(ctx context.Context) (ServerlessList, error) {
	list, err := k.source.Serverless(ctx)
	if err != nil {
		return ServerlessList{}, err
	}
	out := ServerlessList{Skipped: map[string]bool{}}
	for id := range list.Skipped {
		out.Skipped[id] = true
	}
	for _, db := range list.DBs {
		if db.Asleep {
			out.DBs = append(out.DBs, db)
			continue
		}
		reason, err := k.reason(ctx, db.DB)
		if err != nil {
			log.Printf("serverless sleep: %s stays awake, its rules cannot be read: %v", logsafe.Value(db.DB.ProjectID), err)
			out.Skipped[db.DB.ProjectID] = true
			continue
		}
		if reason == "" {
			out.DBs = append(out.DBs, db)
		}
	}
	return out, nil
}

func (k *KeptSource) reason(ctx context.Context, db Database) (string, error) {
	for _, rule := range k.reasons {
		reason, err := rule(ctx, db)
		if reason != "" || err != nil {
			return reason, err
		}
	}
	return "", nil
}

// ReasonReplicationReader is a logical replication reader that is not the platform's.
const ReasonReplicationReader = "a logical replication reader"

// foreignSlotsSQL counts the logical slots the platform's watchers do not own.
// Physical slots are CloudNativePG's copies.
const foreignSlotsSQL = `SELECT count(*) FROM pg_replication_slots
WHERE slot_type = 'logical' AND slot_name NOT IN ('cdc_watcher', '` + config.DocumentDBWatcherSlot + `')`

// ReplicationReaderRule keeps awake a database another system streams from: a
// sleeping database sends nothing and its slot keeps WAL.
func ReplicationReaderRule(exec PodExec) KeepReason {
	return func(ctx context.Context, db Database) (string, error) {
		// The superuser and its database carry the container's name.
		cmd := []string{"psql", "-U", postgresContainer, "-d", postgresContainer, "-AtX", "-v", "ON_ERROR_STOP=1", "-c", foreignSlotsSQL}
		out, err := exec.ExecInPod(ctx, db.Namespace, db.Pod, postgresContainer, cmd)
		if err != nil {
			return "", fmt.Errorf("read the replication slots of %s: %w", db.Pod, err)
		}
		slots, err := strconv.Atoi(strings.TrimSpace(out))
		if err != nil {
			return "", fmt.Errorf("read the replication slots of %s: %w", db.Pod, err)
		}
		if slots > 0 {
			return ReasonReplicationReader, nil
		}
		return "", nil
	}
}
