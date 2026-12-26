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

// KeptAwake is why the database is not put to sleep, or "".
func (l *SleepLoop) KeptAwake(ctx context.Context, db Database) (string, error) {
	for _, rule := range l.cfg.Keep {
		reason, err := rule(ctx, db)
		if reason != "" || err != nil {
			return reason, err
		}
	}
	return "", nil
}

// staysAwake logs why a database is not put to sleep. The deadline holds also
// for a rule whose store takes no context; while such a check still hangs, no
// second one is started for its database.
func (l *SleepLoop) staysAwake(ctx context.Context, db Database) bool {
	ctx, cancel := context.WithTimeout(ctx, l.cfg.KeepTimeout)
	defer cancel()
	type answer struct {
		reason string
		err    error
	}
	project := logsafe.Value(db.ProjectID)
	if _, running := l.checking.LoadOrStore(db.ProjectID, true); running {
		log.Printf("serverless sleep: %s stays awake, the last check of its rules has not returned", project)
		return true
	}
	done := make(chan answer, 1)
	go func() {
		defer l.checking.Delete(db.ProjectID)
		reason, err := l.KeptAwake(ctx, db)
		done <- answer{reason, err}
	}()
	var got answer
	select {
	case got = <-done:
	case <-ctx.Done():
		got.err = ctx.Err()
	}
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

// Why replication keeps a database awake.
const (
	// ReasonReplicationReader is a logical replication reader that is not the platform's.
	ReasonReplicationReader = "a logical replication reader"
	// ReasonSubscription is this database reading from another one.
	ReasonSubscription = "a subscription to another database"
)

// replicationSQL counts the logical slots the platform's watchers do not own
// (physical slots are CloudNativePG's copies) and the enabled subscriptions of
// every database on the server.
const replicationSQL = `SELECT
(SELECT count(*) FROM pg_replication_slots
  WHERE slot_type = 'logical' AND slot_name NOT IN ('cdc_watcher', '` + config.DocumentDBWatcherSlot + `')),
(SELECT count(*) FROM pg_subscription WHERE subenabled)`

// ReplicationRule keeps awake a database another system streams from, or that
// streams from one: asleep it sends and receives nothing, and a slot keeps WAL.
func ReplicationRule(exec PodExec) KeepReason {
	return func(ctx context.Context, db Database) (string, error) {
		// The superuser and its database carry the container's name.
		cmd := []string{"psql", "-U", postgresContainer, "-d", postgresContainer, "-AtX", "-v", "ON_ERROR_STOP=1", "-c", replicationSQL}
		out, err := exec.ExecInPod(ctx, db.Namespace, db.Pod, postgresContainer, cmd)
		if err != nil {
			return "", fmt.Errorf("read the replication of %s: %w", db.Pod, err)
		}
		slots, subscriptions, found := strings.Cut(strings.TrimSpace(out), "|")
		readers, slotsErr := strconv.Atoi(slots)
		publishers, subsErr := strconv.Atoi(subscriptions)
		if !found || slotsErr != nil || subsErr != nil {
			return "", fmt.Errorf("read the replication of %s: unexpected answer %q", db.Pod, strings.TrimSpace(out))
		}
		switch {
		case readers > 0:
			return ReasonReplicationReader, nil
		case publishers > 0:
			return ReasonSubscription, nil
		}
		return "", nil
	}
}
