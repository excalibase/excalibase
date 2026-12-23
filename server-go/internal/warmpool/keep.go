package warmpool

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/logsafe"
)

// KeepReason says why a serverless database must not sleep, or "" (EXC-1164).
type KeepReason func(ctx context.Context, db Database) (string, error)

const (
	// defaultKeepTimeout bounds the rules of one database: past it, it stays awake.
	defaultKeepTimeout = 10 * time.Second
	// keepSideBySide bounds how many databases are checked at once.
	keepSideBySide = 8
)

// unkept asks the keep-awake rules about the idle databases, a few side by
// side, and returns those no rule holds awake, in the order given. One that is
// held, or cannot be checked in time, starts its idle time again.
func (l *SleepLoop) unkept(ctx context.Context, idle []ServerlessDB) []ServerlessDB {
	kept := make([]bool, len(idle))
	turns := make(chan struct{}, keepSideBySide)
	var wg sync.WaitGroup
	for i, db := range idle {
		turns <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-turns }()
			kept[i] = l.staysAwake(ctx, db.DB)
		}()
	}
	wg.Wait()
	var out []ServerlessDB
	for i, db := range idle {
		if kept[i] {
			l.cfg.Tracker.Unreadable(db.DB.ProjectID, l.cfg.Now())
			continue
		}
		out = append(out, db)
	}
	return out
}

// staysAwake logs why a database is not put to sleep. The deadline holds also
// for a rule whose store takes no context.
func (l *SleepLoop) staysAwake(ctx context.Context, db Database) bool {
	ctx, cancel := context.WithTimeout(ctx, l.cfg.KeepTimeout)
	defer cancel()
	type answer struct {
		reason string
		err    error
	}
	done := make(chan answer, 1)
	go func() {
		reason, err := l.keepReason(ctx, db)
		done <- answer{reason, err}
	}()
	var got answer
	select {
	case got = <-done:
	case <-ctx.Done():
		got.err = ctx.Err()
	}
	project := logsafe.Value(db.ProjectID)
	switch {
	case got.err != nil:
		log.Printf("serverless sleep: %s stays awake, its rules cannot be read: %v", project, got.err)
	case got.reason != "":
		log.Printf("serverless sleep: %s stays awake: it has %s", project, got.reason)
	default:
		return false
	}
	return true
}

func (l *SleepLoop) keepReason(ctx context.Context, db Database) (string, error) {
	for _, rule := range l.cfg.Keep {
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
