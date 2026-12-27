package provisioner

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/dbscript"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// ErrCopiesNotReady refuses a change of MySQL users while the primary cannot
// commit: MOCO turns semi-sync on at the primary as soon as the cluster has
// more than one copy, with a timeout of a day, so every commit waits until
// enough copies confirm it. A CREATE USER, ALTER USER or GRANT then waits too,
// while it holds the lock every new login queues behind (MySQL bug 100643),
// and the primary's own health checks queue with them.
var ErrCopiesNotReady = errors.New("copies are being added to this database and it cannot save changes until they are ready; try again when they are ready")

// ErrStatementUnconfirmed is a statement sent to the primary whose end was not seen in time: it may be waiting for a
// copy's confirmation, and it cannot be taken back from here (KILL leaves it waiting on MySQL 8.4). It may still take
// effect once the copies are ready, or have taken effect already; a caller records the new value before sending and
// finishes from that record on the next try.
var ErrStatementUnconfirmed = errors.New("the change was sent to the database but not confirmed in time; it may or may not have taken effect, try again in a few minutes")

// ErrPrimaryNotAnswering is a primary that did not say in time whether it can commit: it takes no new login, because it
// is restarting or an earlier user statement still holds the lock. Nothing was sent.
var ErrPrimaryNotAnswering = errors.New("the database did not answer in time and nothing was changed; try again in a few minutes")

// defaultMySQLProbeTimeout is how long the primary is given to say whether it can commit.
const defaultMySQLProbeTimeout = 10 * time.Second

// statementClientGraceSeconds is how long the client in the pod outlives our own wait, so ours ends first.
const statementClientGraceSeconds = 5

const (
	readClusterFmt = "read MySQL cluster: %w"
	// timeoutCommand ends the client in the pod with the wait for it.
	timeoutCommand     = "timeout"
	mysqlClient        = "mysql"
	timeoutCommand     = "timeout"
	mysqlBatchFlag     = "--batch"
	mysqlSkipNamesFlag = "--skip-column-names"
)

// Names MOCO v0.37.0 sets on the primary (pkg/dbop/replication.go). MySQL 8.4
// still serves the "master" names of the semi-sync plugin; checked on 8.4.10.
const (
	semiSyncEnabled   = "rpl_semi_sync_master_enabled"
	semiSyncWaitCount = "rpl_semi_sync_master_wait_for_slave_count"
	semiSyncClients   = "rpl_semi_sync_master_clients"
)

// mysqlCommitProbeSQL reads, in one answer, whether the primary waits for
// copies and how many semi-sync copies are connected now. A server without the
// semi-sync plugin answers no rows.
const mysqlCommitProbeSQL = "SELECT variable_name, variable_value FROM performance_schema.global_variables " +
	"WHERE variable_name IN ('" + semiSyncEnabled + "', '" + semiSyncWaitCount + "') " +
	"UNION ALL SELECT variable_name, variable_value FROM performance_schema.global_status " +
	"WHERE variable_name IN ('Rpl_semi_sync_master_clients', 'Rpl_semi_sync_master_status')"

// canCommit decides from the probe's answer. The primary commits when it does
// not wait for copies (semi-sync off, or its status OFF, as while new copies
// fill), or when at least as many copies as it waits for are connected: with 3 copies one may be down. The Healthy condition is not asked:
// it is stale right after the copies change and false with one copy down
// although writes work.
func canCommit(out string) (bool, error) {
	values := mysqlVariables(out)
	switch strings.ToUpper(values[semiSyncEnabled]) {
	case "", "OFF", "0":
		return true, nil
	}
	if strings.EqualFold(values[semiSyncStatus], "OFF") {
		return true, nil
	}
	waitFor, err := strconv.Atoi(values[semiSyncWaitCount])
	if err != nil {
		return false, fmt.Errorf("read %s: %q", semiSyncWaitCount, values[semiSyncWaitCount])
	}
	clients, err := strconv.Atoi(values[semiSyncClients])
	if err != nil {
		return false, fmt.Errorf("read %s: %q", semiSyncClients, values[semiSyncClients])
	}
	return clients >= waitFor, nil
}

// readCluster reads the project's MySQL cluster object.
func (p *MySQLProvisioner) readCluster(ctx context.Context, namespace, projectID string) (*unstructured.Unstructured, error) {
	cluster, err := p.client.GetCRD(ctx, k8s.MOCOClusterGVR, namespace, k8s.MySQLClusterName(domain.NewInfraNames(projectID)))
	if err != nil {
		return nil, fmt.Errorf(readClusterFmt, err)
	}
	return cluster, nil
}

// PrimaryCanCommit asks the primary whether a write would be confirmed now.
func (p *MySQLProvisioner) PrimaryCanCommit(ctx context.Context, namespace, projectID string) (bool, error) {
	cluster, err := p.readCluster(ctx, namespace, projectID)
	if err != nil {
		return false, err
	}
	limit := int(p.probeTimeout.Seconds()) + statementClientGraceSeconds
	askCtx, cancel := context.WithTimeout(ctx, p.probeTimeout)
	defer cancel()
	out, err := dbscript.MySQL(askCtx, mysqlCommitProbeSQL+"\n", func(ctx context.Context, script string) (string, error) {
		cmd := []string{timeoutCommand, strconv.Itoa(limit), mysqlClient, "--defaults-extra-file=" + mysqlAdminCnf, mysqlBatchFlag, mysqlSkipNamesFlag, "-e", script}
		return p.client.ExecInPod(ctx, namespace, k8s.MySQLPrimaryPod(cluster), mysqlContainer, cmd)
	})
	if err != nil {
		if ctx.Err() == nil && askCtx.Err() != nil {
			return false, ErrPrimaryNotAnswering
		}
		return false, fmt.Errorf("ask the primary whether it can commit: %w", err)
	}
	return canCommit(out)
}

// RequireCommit is nil when the primary can commit now, ErrCopiesNotReady when
// it cannot, and another error when that could not be found out.
func (p *MySQLProvisioner) RequireCommit(ctx context.Context, namespace, projectID string) error {
	ok, err := p.PrimaryCanCommit(ctx, namespace, projectID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrCopiesNotReady
	}
	return nil
}
