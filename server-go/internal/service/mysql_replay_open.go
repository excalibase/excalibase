package service

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// A server MOCO has loaded holds the customer's events. One that fires once the server takes writes and before
// the replay has ended writes into the data being replayed, which fails the replay or adds rows to it (EXC-1260).

const (
	mysqlSchedulerOffSQL = "SET GLOBAL event_scheduler = OFF;\n"
	// mysqlEventWorkersSQL lists the events already running, which would go on writing.
	mysqlEventWorkersSQL = "SELECT CONCAT('KILL ', PROCESSLIST_ID, ';') FROM performance_schema.threads WHERE NAME = 'thread/sql/event_worker';\n"
)

// writeToShut waits for MOCO to load a cluster that is shut, takes its primary out of read-only, which MOCO does
// only for a cluster it clusters, and replays tail where there is one.
func (a *MySQLBackupAdapter) writeToShut(ctx context.Context, inst *domain.DatabaseInstance, tail *mysqlTail) error {
	if err := a.mysql.AwaitLoaded(ctx, a.poller, inst); err != nil {
		return err
	}
	// The load is the long part: another copy may have the project by now.
	if err := mayGoOnRemoved(ctx); err != nil {
		return err
	}
	run, err := a.primaryBatch(ctx, inst)
	if err != nil {
		return err
	}
	if tail == nil {
		return resumeMySQLWrites(ctx, run, mysqlResumeWritesSQL)
	}
	events, err := openForReplay(ctx, run)
	if err != nil {
		return err
	}
	if err := a.remakeOnceEvents(ctx, run, tail); err != nil {
		return err
	}
	replay := *tail
	replay.events = events
	return a.replayTail(ctx, inst.Namespace, inst.ProjectID, &replay)
}

// openForReplay switches events off and only then lets the server take writes. It returns the scheduler as it
// found it, which the replay puts back.
func openForReplay(ctx context.Context, run mysqlRunner) (string, error) {
	out, err := run(ctx, mysqlSchedulerSQL)
	if err != nil {
		return "", fmt.Errorf("read whether the database runs events: %w", err)
	}
	events := strings.TrimSpace(out)
	switch events {
	case "ON":
		if err := stopEvents(ctx, run); err != nil {
			return "", err
		}
	case "OFF", "DISABLED":
	default:
		return "", fmt.Errorf("the database did not say whether it runs events: %q", events)
	}
	return events, resumeMySQLWrites(ctx, run, mysqlResumeWritesSQL)
}

func stopEvents(ctx context.Context, run mysqlRunner) error {
	running, err := run(ctx, mysqlSchedulerOffSQL+mysqlEventWorkersSQL)
	if err != nil {
		return fmt.Errorf("switch events off for the replay: %w", err)
	}
	for _, kill := range strings.Split(strings.TrimSpace(running), "\n") {
		if kill == "" {
			continue
		}
		// One that ended meanwhile refuses its KILL.
		if _, err := run(ctx, kill+"\n"); err != nil {
			log.Printf("end a running event before the replay: %v", err)
		}
	}
	return nil
}

// loadReplayAndAdmit keeps a new project whose restore has a replay to come closed until the replay has ended,
// as an in-place restore is. During MOCO's own load they are kept off for one copy only (mysql_restore_events.go).
func (a *MySQLBackupAdapter) loadReplayAndAdmit(ctx context.Context, inst *domain.DatabaseInstance, tail *mysqlTail) error {
	if err := a.writeToShut(ctx, inst, tail); err != nil {
		return fmt.Errorf("load %s and replay: %w", k8s.MySQLClusterName(inst.Infra), err)
	}
	return a.AdmitCustomers(ctx, inst)
}
