package service

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/warmpool"
)

// Clients reach Postgres and DocumentDB projects directly too, so the sweep
// reads their work from pg_stat_statements on every instance (EXC-1170).

// errNothingToRead is a database the sweep does not ask: it judges the project
// by what is already recorded.
var errNothingToRead = errors.New("the database has no client work to read")

// postgresReadTimeout bounds one project's reading, so a database that hangs
// cannot use up the sweep's budget.
const postgresReadTimeout = 30 * time.Second

// instanceNamesField is where a CloudNativePG Cluster lists its pods.
const instanceNamesField = "instanceNames"

// The maintenance database bears the superuser's own name.
var clientWorkPsql = []string{"psql", "-U", defaultPostgresSuperuser, "-d", defaultPostgresSuperuser, "-XqAt", "-v", psqlStopOnError, "-f", "-"}

// postgresEngineActivity reads a Postgres project's client work.
type postgresEngineActivity struct {
	svc *ProvisioningService
	now func() time.Time
}

// ClientWork is a fingerprint of every instance's reading: it changes when a
// client ran something, when the counts were reset or went back, when the
// instances changed, and every time while a client statement is running.
func (p postgresEngineActivity) ClientWork(ctx context.Context, inst *domain.DatabaseInstance) (int64, error) {
	if inst.IsReadReplica() {
		return 0, errNothingToRead
	}
	ctx, cancel := context.WithTimeout(ctx, postgresReadTimeout)
	defer cancel()
	instances, err := p.instances(ctx, inst)
	if err != nil {
		return 0, err
	}
	fingerprint := fnv.New64a()
	script := warmpool.ClientWorkScript(inst.DocumentDB)
	for _, instance := range instances {
		reading, err := p.read(ctx, inst, instance, script)
		if err != nil {
			return 0, fmt.Errorf("read client work on %s: %w", instance, err)
		}
		values := []int64{reading.Calls, reading.StatsReset}
		if reading.Running > 0 {
			values = append(values, p.now().UnixNano())
		}
		_, _ = fingerprint.Write([]byte(instance))
		_ = binary.Write(fingerprint, binary.BigEndian, values)
	}
	// Stored in a BIGINT and only ever compared for equality.
	return int64(fingerprint.Sum64()), nil //nolint:gosec // the wrap is harmless
}

// instances are the pods, or the one container, running the database. A
// sleeping database is not asked: that would not count as use, nor wake it.
func (p postgresEngineActivity) instances(ctx context.Context, inst *domain.DatabaseInstance) ([]string, error) {
	if inst.DeploymentMode == domain.ModeDocker {
		return []string{inst.Namespace}, nil
	}
	if p.svc.k8sClient == nil {
		return nil, errors.New("no Kubernetes client is configured")
	}
	cluster, err := p.svc.k8sClient.GetCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, inst.Infra.PostgresCluster())
	if err != nil {
		return nil, fmt.Errorf(readClusterFormat, err)
	}
	if k8s.ClusterAsleep(cluster) {
		return nil, errNothingToRead
	}
	pods, _, _ := unstructured.NestedStringSlice(cluster.Object, cnpgStatusField, instanceNamesField)
	if len(pods) == 0 {
		return nil, errors.New("the cluster reports no instance")
	}
	slices.Sort(pods)
	return pods, nil
}

func (p postgresEngineActivity) read(ctx context.Context, inst *domain.DatabaseInstance, instance, script string) (warmpool.ClientWork, error) {
	var out string
	var err error
	switch {
	case inst.DeploymentMode != domain.ModeDocker:
		out, err = p.svc.k8sClient.ExecInPodStdin(ctx, inst.Namespace, instance, postgresContainer, clientWorkPsql, script)
	case p.svc.dockerClient != nil:
		out, err = p.svc.dockerClient.ExecInContainerStdin(ctx, instance, clientWorkPsql, script)
	default:
		err = errors.New("no container runtime is configured")
	}
	if err != nil {
		return warmpool.ClientWork{}, err
	}
	return warmpool.ParseClientWork(out)
}
