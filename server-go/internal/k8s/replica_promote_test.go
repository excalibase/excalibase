package k8s

import (
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func liveReplica(t *testing.T) *unstructured.Unstructured {
	t.Helper()
	live, err := BuildReadReplicaCluster(replicaOpts())
	if err != nil {
		t.Fatal(err)
	}
	live.SetResourceVersion("42")
	return live
}

func promoteBackup() *BackupOpts {
	return &BackupOpts{Schedule: "0 2 * * *", RetentionDays: 7, Bucket: "platform", SecretName: BackupCredentialsSecretName}
}

// Promotion changes the live object in place: the replica switch and the logins, and nothing else, so the size the
// replica runs at is never rebuilt from a plan that has moved since.
func TestPromoteReplicaCluster_ChangesOnlyTheSwitchAndTheLogins(t *testing.T) {
	live := liveReplica(t)
	before := live.DeepCopy()
	if err := PromoteReplicaCluster(live, replicaOpts(), nil); err != nil {
		t.Fatal(err)
	}
	if on, found, _ := unstructured.NestedBool(live.Object, "spec", "replica", "enabled"); !found || on {
		t.Errorf("the replica switch is still on: %v", live.Object["spec"])
	}
	lines, _, _ := clusterPgHBA(live)
	reference, _ := BuildReadReplicaCluster(func() ReadReplicaOpts { o := replicaOpts(); o.Promoted = true; return o }())
	want, _, _ := clusterPgHBA(reference)
	if !slices.Equal(lines, want) {
		t.Errorf("logins %v, want %v", lines, want)
	}
	unstructured.RemoveNestedField(live.Object, "spec", "replica", "enabled")
	unstructured.RemoveNestedField(before.Object, "spec", "replica", "enabled")
	unstructured.RemoveNestedField(live.Object, pgHBAPath...)
	unstructured.RemoveNestedField(before.Object, pgHBAPath...)
	if !equalObjects(live, before) {
		t.Errorf("more than the switch and the logins changed:\n%v\nwas\n%v", live.Object, before.Object)
	}
	if live.GetResourceVersion() != "42" {
		t.Errorf("the version read was dropped: %q", live.GetResourceVersion())
	}
}

func equalObjects(a, b *unstructured.Unstructured) bool {
	return len(a.Object) == len(b.Object) && jsonOf(a) == jsonOf(b)
}

func jsonOf(obj *unstructured.Unstructured) string {
	out, _ := obj.MarshalJSON()
	return string(out)
}

func TestPromoteReplicaCluster_ArchivesToTheObjectStoreWhenBackupsAreOn(t *testing.T) {
	live := liveReplica(t)
	if err := PromoteReplicaCluster(live, replicaOpts(), promoteBackup()); err != nil {
		t.Fatal(err)
	}
	plugins, _, _ := unstructured.NestedSlice(live.Object, "spec", "plugins")
	if len(plugins) != 1 || plugins[0].(map[string]interface{})["name"] != BarmanCloudPluginName || plugins[0].(map[string]interface{})["isWALArchiver"] != true {
		t.Fatalf("plugins %v", plugins)
	}
	if got := live.GetAnnotations()[SkipEmptyWalArchiveCheckAnnotation]; got != "enabled" {
		t.Errorf("the empty-archive check is not skipped: %v", live.GetAnnotations())
	}
	if err := PromoteReplicaCluster(live, replicaOpts(), promoteBackup()); err != nil {
		t.Fatal(err)
	}
	if again, _, _ := unstructured.NestedSlice(live.Object, "spec", "plugins"); len(again) != 1 {
		t.Errorf("a second promotion added the archiver again: %v", again)
	}
}

func TestPromoteReplicaCluster_NoBackupLeavesNoArchiver(t *testing.T) {
	live := liveReplica(t)
	if err := PromoteReplicaCluster(live, replicaOpts(), nil); err != nil {
		t.Fatal(err)
	}
	if plugins, found, _ := unstructured.NestedSlice(live.Object, "spec", "plugins"); found && len(plugins) > 0 {
		t.Errorf("plugins %v", plugins)
	}
}

func TestPromoteReplicaCluster_KeepsThePluginsTheClusterAlreadyRuns(t *testing.T) {
	live := liveReplica(t)
	existing := []interface{}{map[string]interface{}{"name": "some-other-plugin"}}
	if err := unstructured.SetNestedSlice(live.Object, existing, "spec", "plugins"); err != nil {
		t.Fatal(err)
	}
	if err := PromoteReplicaCluster(live, replicaOpts(), promoteBackup()); err != nil {
		t.Fatal(err)
	}
	plugins, _, _ := unstructured.NestedSlice(live.Object, "spec", "plugins")
	if len(plugins) != 2 || plugins[0].(map[string]interface{})["name"] != "some-other-plugin" {
		t.Errorf("plugins %v", plugins)
	}
}
