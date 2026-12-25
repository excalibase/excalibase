package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// A database with one copy cannot be held read-only: moco-agent takes a
// read-only server for a replica, reports the pod not Ready, and MOCO backs up
// only a Ready pod. It is held offline instead, which shuts out every login
// without CONNECTION_ADMIN, reads included (EXC-1219).

const (
	mysqlSchedulerSQL = "SELECT @@GLOBAL.event_scheduler;\n"
	// The agent and the backup get the right before the door closes, outside
	// the binlog so that no copy or replay carries it. Events run without a
	// connection, so the scheduler stops too.
	mysqlCloseOfflineSQL = `SET SESSION sql_log_bin = 0;
GRANT CONNECTION_ADMIN ON *.* TO 'moco-agent'@'%', 'moco-backup'@'%';
SET SESSION lock_wait_timeout = 20;
SET GLOBAL event_scheduler = OFF;
SET GLOBAL offline_mode = ON;
SELECT @@GLOBAL.offline_mode, @@GLOBAL.event_scheduler, @@GLOBAL.super_read_only, (SELECT COUNT(*) FROM mysql.global_grants WHERE PRIV = 'CONNECTION_ADMIN' AND USER IN ('moco-agent', 'moco-backup'));
`
	mysqlClosedOffline = "1 OFF 0 2"
	// An event already running goes on, and commits, after the scheduler is off
	// and the door shut. A prepared XA transaction no session holds has thread
	// 0: it cannot commit without a login.
	mysqlOpenTransactionsSQL = `SELECT COUNT(*) FROM information_schema.innodb_trx WHERE trx_mysql_thread_id <> 0 AND trx_mysql_thread_id NOT IN (SELECT ID FROM information_schema.PROCESSLIST WHERE USER LIKE 'moco-%');
`
	mysqlEventsOnSQL = "SET GLOBAL event_scheduler = ON;\n"
	// A server that restarted is read-only, which would refuse the revoke; a
	// revoke that fails must not leave the database offline.
	mysqlReopenOfflineSQL = `SET GLOBAL read_only = OFF;
SET GLOBAL offline_mode = OFF;
SET SESSION sql_log_bin = 0;
REVOKE IF EXISTS CONNECTION_ADMIN ON *.* FROM 'moco-agent'@'%', 'moco-backup'@'%';
SELECT @@GLOBAL.offline_mode, @@GLOBAL.super_read_only;
`
	mysqlOpenAgain = "0 0"

	readMySQLClusterFailed = "read the MySQL cluster: %w"
)

// primaryToClose is the answering primary's cluster: whether it holds the only
// copy, and whether such a server runs events.
func (a *MySQLBackupAdapter) primaryToClose(ctx context.Context, inst *domain.DatabaseInstance) (bool, string, error) {
	cluster, err := readCluster(ctx, a.kube, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
	if err != nil || cluster == nil {
		return false, "", fmt.Errorf(readMySQLClusterFailed, errOrNoCluster(err))
	}
	copies, _, _ := unstructured.NestedInt64(cluster.Object, "spec", mocoReplicasField)
	run, err := a.primaryBatch(ctx, inst)
	if err != nil {
		return false, "", err
	}
	if copies > 1 {
		_, err = run(ctx, mysqlAnswersSQL)
		return false, "", err
	}
	out, err := run(ctx, mysqlSchedulerSQL)
	if err != nil {
		return true, "", err
	}
	events := strings.TrimSpace(out)
	if events == "" {
		return true, "", fmt.Errorf("the database did not say whether it runs events")
	}
	return true, events, nil
}

func errOrNoCluster(err error) error {
	if err != nil {
		return err
	}
	return errNoRunningCluster
}

// closeOffline holds the only copy offline, reads that back, and waits until
// no customer session and no transaction is left that could still commit.
func closeOffline(ctx context.Context, run mysqlRunner) error {
	out, err := run(ctx, mysqlCloseOfflineSQL)
	if err != nil {
		return fmt.Errorf("take the database offline: %w", err)
	}
	if strings.Join(strings.Fields(out), " ") != mysqlClosedOffline {
		return fmt.Errorf("the database did not go offline: %q", out)
	}
	return writeStopPoller().WaitUntilReady(ctx, "customer sessions ended", func(ctx context.Context) (bool, error) {
		kills, err := run(ctx, mysqlCustomerSessionsSQL)
		if err != nil {
			return false, err
		}
		if strings.TrimSpace(kills) == "" {
			open, err := run(ctx, mysqlOpenTransactionsSQL)
			return strings.TrimSpace(open) == "0", err
		}
		// A session that ended meanwhile refuses its KILL; the next look settles it.
		_, _ = run(ctx, kills)
		return false, nil
	})
}

// reopenOffline undoes closeOffline, events as they were found. It is safe to
// repeat.
func reopenOffline(ctx context.Context, run mysqlRunner, events string) error {
	statements := mysqlReopenOfflineSQL
	if events == "ON" {
		statements = mysqlEventsOnSQL + statements
	}
	out, err := run(ctx, statements)
	if err != nil {
		return fmt.Errorf("bring the database online: %w", err)
	}
	if strings.Join(strings.Fields(out), " ") != mysqlOpenAgain {
		return fmt.Errorf("the database is still closed: %q", out)
	}
	return nil
}
