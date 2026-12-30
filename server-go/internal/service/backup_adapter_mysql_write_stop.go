package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// MySQL holds writes with super_read_only: reads and replication go on, and no
// login and no event can write (EXC-1219). On Kubernetes a restarted server
// starts read-only anyway; a single host's has to persist the setting.

const (
	// A customer's running statement would hold the switch back.
	mysqlCustomerSessionsSQL = "SELECT CONCAT('KILL ', ID, ';') FROM information_schema.PROCESSLIST " +
		"WHERE USER NOT LIKE 'moco-%' AND USER NOT LIKE 'mysql.%' AND USER NOT IN ('root', 'system user', 'event_scheduler');\n"
	// The server gives up too: a switch left waiting must not land after the release.
	mysqlStopWritesSQL   = "SET SESSION lock_wait_timeout = 20;\nSET GLOBAL super_read_only = ON;\nSELECT @@GLOBAL.super_read_only;\n"
	mysqlAnswersSQL      = "SELECT 1;\n"
	mysqlResumeWritesSQL = "SET GLOBAL read_only = OFF;\nSELECT @@GLOBAL.super_read_only;\n"
	// 0 where customers can write: neither offline nor read-only.
	mysqlHeldClosedSQL = "SELECT @@GLOBAL.offline_mode OR @@GLOBAL.super_read_only;\n"

	// MOCO's backup dumps a replica when there is one, so each must hold what
	// the primary committed before the copy is taken.
	mysqlCommittedSQL       = "SELECT @@GLOBAL.gtid_executed;\n"
	mysqlReplicaCaughtUpSQL = "SELECT WAIT_FOR_EXECUTED_GTID_SET('%s', 30);\n"

	mysqlHostStopWritesSQL   = "SET SESSION lock_wait_timeout = 20;\nSET PERSIST super_read_only = ON;\nSELECT @@GLOBAL.super_read_only;\n"
	mysqlHostResumeWritesSQL = "RESET PERSIST IF EXISTS super_read_only;\n" + mysqlResumeWritesSQL
)

// openingUnderWay is how long an opening may still land: its own limit, and room for the clock of another copy of
// the platform.
const openingUnderWay = writeResumeLimit + 15*time.Second

// mysqlRunner runs a batch of statements as an administrator of one server.
type mysqlRunner func(ctx context.Context, statements string) (string, error)

func stopMySQLWrites(ctx context.Context, run mysqlRunner, stop string) error {
	kills, err := run(ctx, mysqlCustomerSessionsSQL)
	if err == nil && strings.TrimSpace(kills) != "" {
		// A session that ended meanwhile refuses its KILL; the switch below is what counts.
		_, err = run(ctx, kills)
	}
	if err != nil {
		log.Printf("in-place restore: end the customer's sessions: %v", err)
	}
	out, err := run(ctx, stop)
	if err != nil {
		return fmt.Errorf("turn the database read-only: %w", err)
	}
	if strings.TrimSpace(out) != "1" {
		return fmt.Errorf("the database did not turn read-only: %q", out)
	}
	return nil
}

func resumeMySQLWrites(ctx context.Context, run mysqlRunner, resume string) error {
	out, err := run(ctx, resume)
	if err != nil {
		return fmt.Errorf("let the database take writes again: %w", err)
	}
	if strings.TrimSpace(out) != "0" {
		return fmt.Errorf("the database is still read-only: %q", out)
	}
	return nil
}

// StopWrites stops MOCO's clustering, which would undo the switch, and turns
// the primary read-only, or takes an only copy offline. See DatabaseWriteStopper.
func (a *MySQLBackupAdapter) StopWrites(ctx context.Context, inst *domain.DatabaseInstance) error {
	onlyCopy, events, err := a.primaryToClose(ctx, inst)
	if err != nil {
		return errors.Join(ErrNothingClosed, err)
	}
	// Noted on the cluster before the database is touched, for whoever opens it. An opening still under way could
	// land after the copy, unseen, and its rows would go with the database (EXC-1395).
	opening := false
	if err := a.rewriteMySQLCluster(ctx, inst, func(c *unstructured.Unstructured) (*unstructured.Unstructured, bool) {
		if opening = k8s.OpeningSince(c, time.Now().Add(-openingUnderWay)); opening {
			return c, false
		}
		if onlyCopy {
			c = k8s.WithOfflineNoted(c, events)
		}
		return k8s.WithClusteringStopped(c), true
	}); err != nil {
		return err
	}
	if opening {
		return errStillOpening
	}
	err = writeStopPoller().WaitUntilReady(ctx, "MySQL clustering stopped", func(ctx context.Context) (bool, error) {
		cluster, err := readCluster(ctx, a.kube, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
		return err == nil && cluster != nil && k8s.ClusteringIsStopped(cluster), err
	})
	if err != nil {
		return err
	}
	run, err := a.primaryBatch(ctx, inst)
	if err != nil {
		return err
	}
	if onlyCopy {
		return closeOffline(ctx, run)
	}
	if err := stopMySQLWrites(ctx, run, mysqlStopWritesSQL); err != nil {
		return err
	}
	return a.waitForReplicas(ctx, inst, run)
}

// waitForReplicas returns once every replica has executed all the primary had.
func (a *MySQLBackupAdapter) waitForReplicas(ctx context.Context, inst *domain.DatabaseInstance, primary mysqlRunner) error {
	cluster, err := readCluster(ctx, a.kube, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
	if err != nil || cluster == nil {
		return errors.Join(errNoRunningCluster, err)
	}
	instances, _, _ := unstructured.NestedInt64(cluster.Object, "spec", mocoReplicasField)
	if instances < 2 {
		return nil
	}
	out, err := primary(ctx, mysqlCommittedSQL)
	if err != nil {
		return fmt.Errorf("read what the primary committed: %w", err)
	}
	// A batch client writes the set's line breaks as the two characters \n.
	committed := strings.TrimSpace(strings.NewReplacer(`\n`, "", "\n", "").Replace(out))
	for n := range instances {
		pod := k8s.MySQLPodName(inst.Infra, n)
		if pod == k8s.MySQLPrimaryPod(cluster) {
			continue
		}
		out, err := a.mysqlBatch(ctx, inst.Namespace, pod, fmt.Sprintf(mysqlReplicaCaughtUpSQL, committed))
		if err != nil {
			return fmt.Errorf("ask replica %s: %w", pod, err)
		}
		if strings.TrimSpace(out) != "0" {
			return fmt.Errorf("replica %s has not caught up with the primary", pod)
		}
	}
	return nil
}

// ResumeWrites opens the primary the way it was closed, reads that back, and
// hands the cluster back to MOCO. A cluster that is gone, or the rebuilt one, needs
// nothing. When the primary cannot be asked, MOCO gets the cluster back anyway,
// so that it can fail over, and the next try reads again.
func (a *MySQLBackupAdapter) ResumeWrites(ctx context.Context, inst *domain.DatabaseInstance) error {
	cluster, err := readCluster(ctx, a.kube, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
	if err != nil {
		return fmt.Errorf(readMySQLClusterFailed, err)
	}
	// What a customer wrote into a database that is being removed would go with it.
	if cluster == nil || cluster.GetDeletionTimestamp() != nil || !k8s.RestoreStoppedWrites(cluster) {
		return nil
	}
	// The cluster is written before the database takes a write again, so that a run removing it at the version
	// it read is refused (EXC-1395).
	mark, going := newStopRun(), false
	if err := a.rewriteMySQLCluster(ctx, inst, func(c *unstructured.Unstructured) (*unstructured.Unstructured, bool) {
		going = c.GetDeletionTimestamp() != nil
		return k8s.WithWritesReopening(c, mark), !going
	}); err != nil {
		return fmt.Errorf("note that the database is being opened: %w", err)
	}
	if going {
		return nil
	}
	run, err := a.primaryBatch(ctx, inst)
	if err == nil {
		if events, offline := k8s.OfflineNoted(cluster); offline {
			err = reopenOffline(ctx, run, events)
		} else {
			err = resumeMySQLWrites(ctx, run, mysqlResumeWritesSQL)
		}
	}
	rewrite := k8s.WithoutClusteringStop
	if err != nil {
		// MOCO makes the primary writable, so the mark goes back on: a later restore may have taken it away.
		rewrite = func(c *unstructured.Unstructured) (*unstructured.Unstructured, bool) {
			back, differs := k8s.WithClusteringHandedBack(c)
			return k8s.WithWritesReopening(back, mark), differs
		}
	}
	if werr := a.rewriteMySQLCluster(ctx, inst, rewrite); werr != nil && !errors.Is(werr, errNoRunningCluster) {
		return errors.Join(err, werr)
	}
	return err
}

// takesWrites says the primary answered that customers can write. A run that lost its lease can open a database
// after a later restore closed it, before the cluster says so. No answer is no proof: a broken database is
// what restores are for.
func (a *MySQLBackupAdapter) takesWrites(ctx context.Context, inst *domain.DatabaseInstance) bool {
	ctx, cancel := context.WithTimeout(ctx, openingTryLimit)
	defer cancel()
	run, err := a.primaryBatch(ctx, inst)
	if err != nil {
		return false
	}
	out, err := run(ctx, mysqlHeldClosedSQL)
	return err == nil && strings.TrimSpace(out) == "0"
}

func (a *MySQLBackupAdapter) rewriteMySQLCluster(ctx context.Context, inst *domain.DatabaseInstance,
	rewrite func(*unstructured.Unstructured) (*unstructured.Unstructured, bool)) error {
	return rewriteCluster(ctx, a.kube, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra), rewrite)
}

func (a *MySQLBackupAdapter) primaryBatch(ctx context.Context, inst *domain.DatabaseInstance) (mysqlRunner, error) {
	pod, err := a.primaryPod(ctx, inst)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, statements string) (string, error) {
		return a.mysqlBatch(ctx, inst.Namespace, pod, statements)
	}, nil
}

func (a *MySQLBackupAdapter) primaryPod(ctx context.Context, inst *domain.DatabaseInstance) (string, error) {
	if a.streamer == nil {
		return "", errors.New("stopping writes needs pod exec, which is not wired")
	}
	cluster, err := readCluster(ctx, a.kube, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
	if err != nil {
		return "", fmt.Errorf(readMySQLClusterFailed, err)
	}
	if cluster == nil {
		return "", errNoRunningCluster
	}
	return k8s.MySQLPrimaryPod(cluster), nil
}
