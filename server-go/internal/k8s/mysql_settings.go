package k8s

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// A plan's mysqld settings are written under a name of their own, and the one cluster write that changes
// the size names them: mysqld never starts with one plan's settings on another's size (EXC-1244).

// ownSettingsSuffix is what WithOwnSettingsName adds to the fixed name.
var ownSettingsSuffix = regexp.MustCompile(`^-[0-9a-f]{10}$`)

// WithOwnSettingsName is a copy of the settings named after what they say.
func WithOwnSettingsName(settings *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	data, err := json.Marshal(settings.Object["data"])
	if err != nil {
		return nil, fmt.Errorf("name the mysqld settings: %w", err)
	}
	sum := sha256.Sum256(data)
	named := settings.DeepCopy()
	named.SetName(fmt.Sprintf("%s-%x", settings.GetName(), sum[:5]))
	return named, nil
}

// MySQLClusterSettingsName is the settings object the cluster names.
func MySQLClusterSettingsName(cluster *unstructured.Unstructured) string {
	name, _, _ := unstructured.NestedString(cluster.Object, "spec", mocoSettingsField)
	return name
}

// RemoveUnusedMySQLSettings removes the database's settings objects the cluster does not name. The caller
// holds the project, so none of them is about to be named. A cluster that is open and still reads the settings a
// restore held events off with is given the database's own back instead, and the next call removes the copy.
func RemoveUnusedMySQLSettings(ctx context.Context, kube KubeClient, cluster *unstructured.Unstructured) error {
	named := MySQLClusterSettingsName(cluster)
	if named == "" {
		return nil
	}
	settings, err := NamedMySQLSettings(ctx, kube, cluster)
	if err != nil {
		return err
	}
	if settings.GetAnnotations()[settingsBeforeRestore] != "" {
		// Shut: the write that opens it names them again, and needs them kept until then (EXC-1370).
		if ShutForRestore(cluster) {
			return nil
		}
		return giveOwnSettingsBack(ctx, kube, cluster)
	}
	return RemoveMySQLSettings(ctx, kube, cluster.GetNamespace(), cluster.GetName()+mysqlSettingsSuffix, named)
}

func giveOwnSettingsBack(ctx context.Context, kube KubeClient, cluster *unstructured.Unstructured) error {
	own, err := withOwnSettings(ctx, kube, cluster)
	if err != nil {
		return err
	}
	if err := kube.UpdateCRD(ctx, MOCOClusterGVR, cluster.GetNamespace(), own); err != nil {
		return fmt.Errorf("name the database's mysqld settings again: %w", err)
	}
	return nil
}

// RemoveMySQLSettings removes every settings object made under the fixed name base, except keep.
func RemoveMySQLSettings(ctx context.Context, kube KubeClient, namespace, base, keep string) error {
	objects, err := kube.ListCRDs(ctx, ConfigMapGVR, namespace)
	if err != nil {
		return fmt.Errorf("list mysqld settings: %w", err)
	}
	var failed []error
	for _, object := range objects {
		suffix, ours := strings.CutPrefix(object.GetName(), base)
		if !ours || object.GetName() == keep || (suffix != "" && !ownSettingsSuffix.MatchString(suffix)) {
			continue
		}
		if err := kube.DeleteCRD(ctx, ConfigMapGVR, namespace, object.GetName()); err != nil {
			failed = append(failed, fmt.Errorf("delete mysqld settings %s: %w", object.GetName(), err))
		}
	}
	return errors.Join(failed...)
}
