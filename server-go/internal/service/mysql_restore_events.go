package service

import (
	"context"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1370: a restoring cluster of one copy reads settings with events off while MOCO, and then this platform,
// load and replay (k8s.HoldMySQLEvents). The write that hands the database over names its own settings again, which
// makes MOCO restart its servers with events on.

// openWith opens a shut cluster and, in the same write, names own as its settings (empty: they stay).
func openWith(own string) func(*unstructured.Unstructured) (*unstructured.Unstructured, bool) {
	return func(cluster *unstructured.Unstructured) (*unstructured.Unstructured, bool) {
		opened, shut := k8s.WithoutRestoreShut(cluster)
		if shut && own != "" {
			opened = k8s.WithMySQLSettings(opened, own)
		}
		return opened, shut
	}
}

// eventsBack gives a copy MOCO opened itself its own settings, and answers once events run.
func (a *MySQLBackupAdapter) eventsBack(ctx context.Context, inst *domain.DatabaseInstance, instances int) error {
	cluster, err := a.kube.GetCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
	if err != nil {
		return fmt.Errorf(readMySQLClusterOfFailed, inst.ProjectID, err)
	}
	own, err := k8s.MySQLSettingsBeforeRestore(ctx, a.kube, cluster)
	if err != nil || own == "" {
		return err
	}
	err = a.rewriteMySQLCluster(ctx, inst, func(live *unstructured.Unstructured) (*unstructured.Unstructured, bool) {
		return k8s.WithMySQLSettings(live, own), k8s.MySQLClusterSettingsName(live) != own
	})
	if err != nil {
		return err
	}
	if err := a.awaitEventsBack(ctx, a.poller, inst, instances); err != nil {
		return fmt.Errorf(wrappedPair, errOpenedUnfinished, err)
	}
	return nil
}

// awaitEventsBack returns once every server answers that it runs events, which only a server restarted on the
// database's own settings does, and the database serves again after those restarts.
func (a *MySQLBackupAdapter) awaitEventsBack(ctx context.Context, poller provisioner.Poller, inst *domain.DatabaseInstance, instances int) error {
	err := poller.WaitUntilReady(ctx, "events of the restored database on again", func(ctx context.Context) (bool, error) {
		for n := range instances {
			out, err := a.mysqlBatch(ctx, inst.Namespace, k8s.MySQLPodName(inst.Infra, int64(n)), mysqlSchedulerSQL)
			// A server that is restarting does not answer yet.
			if err != nil || strings.TrimSpace(out) != "ON" {
				return false, nil
			}
		}
		return true, nil
	})
	if err != nil {
		return err
	}
	return a.mysql.AwaitRestored(ctx, poller, inst.Namespace, inst.ProjectID, instances)
}
