package k8s

import (
	"context"
	"errors"
	"fmt"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// EXC-1370: MOCO loads a restore's dump, and replays its own binary logs, on a server that takes writes, where
// the customer's events would run and write into the data being restored. A restoring cluster therefore reads a
// copy of its mysqld settings with the event scheduler off, from its first start. The database's own settings are
// not rewritten; naming them again restarts the servers with events as before.
//
// Only a database with one copy gets this. With more, that restart moves the primary, and MySQL keeps every
// event disabled on the new one.

const (
	schedulerSetting = "event_scheduler"
	// settingsBeforeRestore, on a held copy, names the settings the database reads once it is restored.
	settingsBeforeRestore = "excalibase.io/settings-before-restore"
)

// HoldMySQLEvents returns the cluster a restore is to create, judged on the copies that one runs. With one copy
// it writes that copy of the settings the cluster names and the returned cluster reads it; settings that already
// choose for the scheduler, a held copy among them, are left and nothing is written. With more copies nothing is
// written, and a cluster that still reads a held copy reads the database's own settings instead.
func HoldMySQLEvents(ctx context.Context, kube KubeClient, cluster *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	if copies, _, _ := unstructured.NestedInt64(cluster.Object, "spec", replicasSpecField); copies > 1 {
		return withOwnSettings(ctx, kube, cluster)
	}
	own, err := NamedMySQLSettings(ctx, kube, cluster)
	if err != nil || SetsScheduler(own) {
		return cluster, err
	}
	held, err := WithOwnSettingsName(heldSettings(own, cluster.GetName()+mysqlSettingsSuffix))
	if err != nil {
		return nil, err
	}
	if err := kube.ApplyCRD(ctx, ConfigMapGVR, cluster.GetNamespace(), held); err != nil {
		return nil, fmt.Errorf("write the mysqld settings with events off: %w", err)
	}
	return WithMySQLSettings(cluster, held.GetName()), nil
}

// withOwnSettings is the cluster reading the database's own settings; itself when it reads no held copy.
func withOwnSettings(ctx context.Context, kube KubeClient, cluster *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	own, err := MySQLSettingsBeforeRestore(ctx, kube, cluster)
	if err != nil || own == "" {
		return cluster, err
	}
	return WithMySQLSettings(cluster, own), nil
}

func heldSettings(own *unstructured.Unstructured, name string) *unstructured.Unstructured {
	data, _, _ := unstructured.NestedMap(own.Object, "data")
	if data == nil {
		data = map[string]interface{}{}
	}
	data[schedulerSetting] = "OFF"
	held := &unstructured.Unstructured{Object: map[string]interface{}{"data": data}}
	held.SetAPIVersion("v1")
	held.SetKind("ConfigMap")
	held.SetName(name)
	held.SetNamespace(own.GetNamespace())
	held.SetLabels(own.GetLabels())
	held.SetAnnotations(map[string]string{settingsBeforeRestore: own.GetName()})
	return held
}

// MySQLSettingsBeforeRestore is what a cluster that reads a held copy has to read again, once it is known to be
// there; empty for any other cluster.
func MySQLSettingsBeforeRestore(ctx context.Context, kube KubeClient, cluster *unstructured.Unstructured) (string, error) {
	held, err := NamedMySQLSettings(ctx, kube, cluster)
	if err != nil {
		return "", err
	}
	own := held.GetAnnotations()[settingsBeforeRestore]
	if own == "" {
		return "", nil
	}
	if _, err := kube.GetCRD(ctx, ConfigMapGVR, cluster.GetNamespace(), own); err != nil {
		return "", fmt.Errorf("read the database's mysqld settings %s: %w", own, err)
	}
	return own, nil
}

// NamedMySQLSettings reads the settings object the cluster names.
func NamedMySQLSettings(ctx context.Context, kube KubeClient, cluster *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	name := MySQLClusterSettingsName(cluster)
	if name == "" {
		return nil, errors.New("the cluster names no mysqld settings")
	}
	settings, err := kube.GetCRD(ctx, ConfigMapGVR, cluster.GetNamespace(), name)
	if err != nil {
		return nil, fmt.Errorf("read the mysqld settings %s: %w", name, err)
	}
	return settings, nil
}

// WithMySQLSettings is a copy of the cluster that reads the named settings.
func WithMySQLSettings(cluster *unstructured.Unstructured, name string) *unstructured.Unstructured {
	changed := cluster.DeepCopy()
	_ = unstructured.SetNestedField(changed.Object, name, "spec", mocoSettingsField)
	return changed
}

// SetsScheduler says the settings choose what the event scheduler does.
func SetsScheduler(config *unstructured.Unstructured) bool {
	_, set, _ := unstructured.NestedFieldNoCopy(config.Object, "data", schedulerSetting)
	return set
}
