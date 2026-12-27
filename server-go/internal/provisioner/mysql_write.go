package provisioner

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// ErrMySQLWriteUnknown is a cluster write that failed and could not be read back: the cluster may run it.
var ErrMySQLWriteUnknown = errors.New("the MySQL cluster may or may not have taken the change")

// cleanupTimeout bounds reading a failed write back and putting settings back.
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
		return errors.Join(writeErr, ErrMySQLWriteUnknown, fmt.Errorf("read MySQL cluster back: %w", err))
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

func holdsPlan(plan config.TierConfig, disk string) func(*unstructured.Unstructured) bool {
	return func(cluster *unstructured.Unstructured) bool {
		want, err := config.MySQLPlan(plan)
		if err != nil {
			return false
		}
		cpu, memory := k8s.MySQLClusterResources(cluster)
		instances, _, _ := unstructured.NestedInt64(cluster.Object, "spec", mysqlReplicasField)
		return instances == int64(want.Instances) && sameAmount(cpu, want.CPU) && sameAmount(memory, want.Memory) && holdsDisk(disk)(cluster)
	}
}

// sameAmount compares by value: "0.5" and "500m" are one size.
func sameAmount(a, b string) bool {
	first, errFirst := resource.ParseQuantity(a)
	second, errSecond := resource.ParseQuantity(b)
	return errFirst == nil && errSecond == nil && first.Cmp(second) == 0
}

// currentSettings is the mysqld settings as they are, to put back; nil when there are none.
func (p *MySQLProvisioner) currentSettings(ctx context.Context, namespace, name string) (*unstructured.Unstructured, error) {
	exists, err := p.client.CRDExists(ctx, k8s.ConfigMapGVR, namespace, name)
	if err != nil || !exists {
		return nil, err
	}
	settings, err := p.client.GetCRD(ctx, k8s.ConfigMapGVR, namespace, name)
	if err != nil {
		return nil, fmt.Errorf("read mysqld settings: %w", err)
	}
	previous := settings.DeepCopy()
	previous.SetResourceVersion("")
	return previous, nil
}

func (p *MySQLProvisioner) restoreSettings(ctx context.Context, namespace string, previous *unstructured.Unstructured) error {
	if previous == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	if err := p.client.ApplyCRD(ctx, k8s.ConfigMapGVR, namespace, previous.DeepCopy()); err != nil {
		return fmt.Errorf("put the mysqld settings back: %w", err)
	}
	return nil
}
