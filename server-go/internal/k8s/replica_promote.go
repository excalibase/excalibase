package k8s

import (
	"fmt"
	"slices"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	pluginsField    = "plugins"
	walCheckSkipped = "enabled"
)

// PromoteReplicaCluster turns a replica's live cluster into a standalone primary, in place (EXC-956). It switches
// spec.replica off, which is all CloudNativePG needs to promote, opens again the password logins a replica closes,
// and, when backups are on, names the Barman Cloud archiver. Everything else the object carries stays as the
// caller read it, including its resourceVersion, so the size it runs at is never rebuilt from a plan that has moved.
// opts is only what the standalone logins are rendered from.
func PromoteReplicaCluster(live *unstructured.Unstructured, opts ReadReplicaOpts, backup *BackupOpts) error {
	opts.Promoted = true
	reference, err := BuildReadReplicaCluster(opts)
	if err != nil {
		return err
	}
	logins, found, err := clusterPgHBA(reference)
	if err != nil || !found {
		return fmt.Errorf("render the promoted logins: %w", err)
	}
	if err := unstructured.SetNestedField(live.Object, false, "spec", "replica", replicaEnabledKey); err != nil {
		return err
	}
	if err := setClusterHBA(live, logins); err != nil {
		return err
	}
	if backup == nil {
		return nil
	}
	return archiveToObjectStore(live, opts.Cluster.ProjectID)
}

// archiveToObjectStore adds the Barman Cloud archiver once and tells CloudNativePG not to look for an empty archive,
// which a prefix-scoped credential cannot do.
func archiveToObjectStore(live *unstructured.Unstructured, projectID string) error {
	plugins, _, err := unstructured.NestedSlice(live.Object, "spec", pluginsField)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(plugins, func(plugin interface{}) bool {
		entry, ok := plugin.(map[string]interface{})
		return ok && entry["name"] == BarmanCloudPluginName
	}) {
		plugins = append(plugins, backupPlugin(projectID))
	}
	if err := unstructured.SetNestedSlice(live.Object, plugins, "spec", pluginsField); err != nil {
		return err
	}
	annotations := live.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[SkipEmptyWalArchiveCheckAnnotation] = walCheckSkipped
	live.SetAnnotations(annotations)
	return nil
}
