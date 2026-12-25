package provisioner

import (
	"context"
	"errors"
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/dbscript"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// MySQLStatementBudgetHealSQL moves a running server's statement limit from the server setting to the logins'
// init_connect (see k8s.MySQLStatementBudget). Both are dynamic, so nothing restarts; on a server already
// moved it changes nothing. Sessions already open keep their limit.
const MySQLStatementBudgetHealSQL = "SET GLOBAL init_connect = IF(@@GLOBAL.max_execution_time > 0, " +
	"CONCAT('SET@@SESSION.max_execution_time=IF(LEFT(CURRENT_USER(),5)=0x6D6F636F2D,0,', @@GLOBAL.max_execution_time, ')'), " +
	"@@GLOBAL.init_connect);\nSET GLOBAL max_execution_time = 0;"

// mysqlReplicasField is where a MySQLCluster says how many instances it has.
const mysqlReplicasField = "replicas"

// statementBudgetHealLimit bounds one database's healing.
const statementBudgetHealLimit = 30 * time.Second

// HealStatementBudget heals the single host's mysqld.
func (p *DockerMySQLProvisioner) HealStatementBudget(ctx context.Context, namespace, _ string) error {
	ctx, cancel := context.WithTimeout(ctx, statementBudgetHealLimit)
	defer cancel()
	_, err := dbscript.MySQL(ctx, MySQLStatementBudgetHealSQL, p.into(namespace))
	return err
}

// HealStatementBudget heals every instance: MOCO dumps from a replica where there is one.
func (p *MySQLProvisioner) HealStatementBudget(ctx context.Context, namespace, projectID string) error {
	ctx, cancel := context.WithTimeout(ctx, statementBudgetHealLimit)
	defer cancel()
	names := domain.NewInfraNames(projectID)
	cluster, err := p.client.GetCRD(ctx, k8s.MOCOClusterGVR, namespace, k8s.MySQLClusterName(names))
	if err != nil {
		return fmt.Errorf("read MySQL cluster: %w", err)
	}
	instances, _, _ := unstructured.NestedInt64(cluster.Object, "spec", mysqlReplicasField)
	var failures []error
	for i := int64(0); i < instances; i++ {
		pod := k8s.MySQLPodName(names, i)
		if _, err := dbscript.MySQL(ctx, MySQLStatementBudgetHealSQL, dbscript.Run(p.podQuery(namespace, pod))); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", pod, err))
		}
	}
	return errors.Join(failures...)
}
