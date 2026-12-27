package provisioner

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/logsafe"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// ErrClusterWriteUnknown is a cluster write that failed and could not be read back: the cluster may run it.
var ErrClusterWriteUnknown = errors.New("the database cluster may or may not have taken the change")

// cleanupTimeout bounds reading a failed write back and removing old settings.
const cleanupTimeout = 30 * time.Second

type clusterChange func(*unstructured.Unstructured) (*unstructured.Unstructured, error)

// writeCluster is updateCluster, with a failed write judged by what the cluster then holds: a write can be
// taken and still answer with a timeout. It reads even when the caller has given up.
func (p *MySQLProvisioner) writeCluster(ctx context.Context, namespace, projectID string, change clusterChange,
	holds func(*unstructured.Unstructured) bool) error {
	sent := ""
	writeErr := p.updateCluster(ctx, namespace, projectID, func(cluster *unstructured.Unstructured) (*unstructured.Unstructured, error) {
		changed, err := change(cluster)
		if err == nil {
			sent = cluster.GetName()
		}
		return changed, err
	})
	if writeErr == nil || sent == "" {
		return writeErr
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	cluster, err := p.client.GetCRD(ctx, k8s.MOCOClusterGVR, namespace, sent)
	if err != nil {
		return errors.Join(writeErr, ErrClusterWriteUnknown, fmt.Errorf("read MySQL cluster back: %w", err))
	}
	if holds(cluster) {
		return nil
	}
	return writeErr
}

func holdsDisk(disk string) func(*unstructured.Unstructured) bool {
	return func(cluster *unstructured.Unstructured) bool {
		held, err := k8s.MySQLPlanDisk(cluster)
		return err == nil && sameAmount(held.String(), disk)
	}
}

// MySQLClusterHasSize is whether the cluster already has the plan's instances, CPU, memory and that disk.
func MySQLClusterHasSize(cluster *unstructured.Unstructured, plan config.TierConfig, disk string) bool {
	want, err := config.MySQLPlan(plan)
	if err != nil {
		return false
	}
	cpu, memory := k8s.MySQLClusterResources(cluster)
	instances, _, _ := unstructured.NestedInt64(cluster.Object, "spec", mysqlReplicasField)
	return instances == int64(want.Instances) && sameAmount(cpu, want.CPU) && sameAmount(memory, want.Memory) && holdsDisk(disk)(cluster)
}

// holdsPlan is whether the cluster took a plan write: the size, and the settings it names.
func holdsPlan(plan config.TierConfig, disk, settings string) func(*unstructured.Unstructured) bool {
	return func(cluster *unstructured.Unstructured) bool {
		return k8s.MySQLClusterSettingsName(cluster) == settings && MySQLClusterHasSize(cluster, plan, disk)
	}
}

// removeOldSettings removes the settings the cluster no longer names. What is left over does no harm and the
// periodic check removes it, so a failure here does not fail the change.
func (p *MySQLProvisioner) removeOldSettings(ctx context.Context, namespace, cluster string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	current, err := p.client.GetCRD(ctx, k8s.MOCOClusterGVR, namespace, cluster)
	if err == nil {
		err = k8s.RemoveUnusedMySQLSettings(ctx, p.client, current)
	}
	if err != nil {
		log.Printf("WARN: remove old mysqld settings of %s: %v", logsafe.Value(cluster), err)
	}
}

// sameAmount compares by value: "0.5" and "500m" are one size.
func sameAmount(a, b string) bool {
	first, errFirst := resource.ParseQuantity(a)
	second, errSecond := resource.ParseQuantity(b)
	return errFirst == nil && errSecond == nil && first.Cmp(second) == 0
}
