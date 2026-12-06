package k8s

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func replicaOpts() ReadReplicaOpts {
	return ReadReplicaOpts{
		Cluster:         clusterOpts("rep-db", "org-rep"),
		SourceProjectID: "src-db",
		SourceNamespace: "org-src",
		SourceInfra:     domain.NewInfraNames("src-db"),
		StreamingUser:   "replica_reader_rep",
		PasswordSecret:  "rep-db-streaming",
		CASecret:        "rep-db-source-ca",
	}
}

func replicaSpec(t *testing.T, obj *unstructured.Unstructured) map[string]interface{} {
	t.Helper()
	return obj.Object["spec"].(map[string]interface{})
}

const replicaTestSource = "src-db-postgres"

func TestBuildReadReplicaCluster_StreamsFromTheSourceAndIsReadOnly(t *testing.T) {
	obj, err := BuildReadReplicaCluster(replicaOpts())
	if err != nil {
		t.Fatalf("BuildReadReplicaCluster: %v", err)
	}
	spec := replicaSpec(t, obj)
	replica := spec["replica"].(map[string]interface{})
	if replica["enabled"] != true || replica["source"] != replicaTestSource {
		t.Errorf("replica block: %v", replica)
	}
	base := spec["bootstrap"].(map[string]interface{})["pg_basebackup"].(map[string]interface{})
	if base["source"] != replicaTestSource {
		t.Errorf("bootstrap: %v", base)
	}
	if _, initdb := spec["bootstrap"].(map[string]interface{})["initdb"]; initdb {
		t.Error("a replica must not run initdb")
	}
	if meta := obj.Object["metadata"].(map[string]interface{}); meta["name"] != "rep-db-postgres" || meta["namespace"] != "org-rep" {
		t.Errorf("metadata: %v", meta)
	}
}

func TestBuildReadReplicaCluster_ReachesTheSourceOverVerifiedTLSWithAPasswordRole(t *testing.T) {
	obj, _ := BuildReadReplicaCluster(replicaOpts())
	external := replicaSpec(t, obj)["externalClusters"].([]interface{})
	if len(external) != 1 {
		t.Fatalf("externalClusters: %v", external)
	}
	source := external[0].(map[string]interface{})
	params := source["connectionParameters"].(map[string]interface{})
	want := map[string]string{
		"host":    "src-db-postgres-rw.org-src.svc",
		"user":    "replica_reader_rep",
		"dbname":  "postgres",
		"sslmode": "verify-full",
	}
	for key, value := range want {
		if params[key] != value {
			t.Errorf("connectionParameters[%s] = %v, want %s", key, params[key], value)
		}
	}
	if source["name"] != replicaTestSource {
		t.Errorf("name: %v", source["name"])
	}
	if pw := source["password"].(map[string]interface{}); pw["name"] != "rep-db-streaming" || pw["key"] != "password" {
		t.Errorf("password secret: %v", pw)
	}
	if ca := source["sslRootCert"].(map[string]interface{}); ca["name"] != "rep-db-source-ca" || ca["key"] != "ca.crt" {
		t.Errorf("ca secret: %v", ca)
	}
}

func TestBuildReadReplicaCluster_OneCopyNoBackupsAndPreferredSpreadFromTheSource(t *testing.T) {
	opts := replicaOpts()
	opts.Cluster.Tier.Instances = 3
	opts.Cluster.Backup = &BackupOpts{Schedule: "0 0 * * *", Bucket: "b", SecretName: "s"}
	obj, err := BuildReadReplicaCluster(opts)
	if err != nil {
		t.Fatal(err)
	}
	spec := replicaSpec(t, obj)
	if spec["instances"] != int64(1) {
		t.Errorf("instances = %v, want 1: a replica is one copy", spec["instances"])
	}
	if _, has := spec["plugins"]; has {
		t.Error("a replica must not archive WAL or back up while it is a replica")
	}
	affinity := spec["affinity"].(map[string]interface{})
	if affinity["podAntiAffinityType"] != "preferred" {
		t.Errorf("anti-affinity: %v", affinity)
	}
	preferred := affinity["additionalPodAntiAffinity"].(map[string]interface{})["preferredDuringSchedulingIgnoredDuringExecution"].([]interface{})
	term := preferred[0].(map[string]interface{})["podAffinityTerm"].(map[string]interface{})
	if term["topologyKey"] != "kubernetes.io/hostname" {
		t.Errorf("term: %v", term)
	}
	labels := term["labelSelector"].(map[string]interface{})["matchLabels"].(map[string]interface{})
	if labels["cnpg.io/cluster"] != replicaTestSource {
		t.Errorf("must steer away from the source's pods: %v", labels)
	}
	if ns := term["namespaces"].([]interface{}); len(ns) != 1 || ns[0] != "org-src" {
		t.Errorf("source namespace: %v", ns)
	}
}

// The source is named by its stored names: a public id that differs from the project id is followed.
func TestBuildReadReplicaCluster_NamesTheSourceByItsStoredNames(t *testing.T) {
	opts := replicaOpts()
	opts.SourceInfra = domain.NewInfraNames("db-pub1")
	object, err := BuildReadReplicaCluster(opts)
	if err != nil {
		t.Fatal(err)
	}
	spec := object.Object["spec"].(map[string]interface{})
	if replica := spec["replica"].(map[string]interface{}); replica["source"] != "db-pub1-postgres" {
		t.Errorf("replica source = %v, want db-pub1-postgres", replica["source"])
	}
}

func TestBuildReadReplicaCluster_RefusesAnIncompleteSource(t *testing.T) {
	for name, mutate := range map[string]func(*ReadReplicaOpts){
		"no source project":   func(o *ReadReplicaOpts) { o.SourceProjectID = "" },
		"no stored names":     func(o *ReadReplicaOpts) { o.SourceInfra = domain.InfraNames{} },
		"no source ns":        func(o *ReadReplicaOpts) { o.SourceNamespace = "" },
		"no streaming user":   func(o *ReadReplicaOpts) { o.StreamingUser = "" },
		"no password secret":  func(o *ReadReplicaOpts) { o.PasswordSecret = "" },
		"no ca secret":        func(o *ReadReplicaOpts) { o.CASecret = "" },
		"streams from itself": func(o *ReadReplicaOpts) { o.SourceProjectID = o.Cluster.ProjectID },
		"incomplete tier":     func(o *ReadReplicaOpts) { o.Cluster.Tier.CPU = "" },
	} {
		opts := replicaOpts()
		mutate(&opts)
		if _, err := BuildReadReplicaCluster(opts); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	opts := replicaOpts()
	opts.Cluster.Tier.CPU = ""
	if _, err := BuildReadReplicaCluster(opts); !errors.Is(err, ErrTierSizingIncomplete) {
		t.Errorf("tier error = %v", err)
	}
}

func TestBuildReadReplicaCluster_OnlyTheReadOnlyLoginMayConnectWithAPassword(t *testing.T) {
	obj, err := BuildReadReplicaCluster(replicaOpts())
	if err != nil {
		t.Fatal(err)
	}
	lines, _, _ := unstructured.NestedStringSlice(obj.Object, "spec", "postgresql", "pg_hba")
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) >= 5 && fields[2] == "app" && fields[len(fields)-1] == "scram-sha-256" {
			t.Errorf("the owner login is open on a replica: %q", line)
		}
	}
	if !slices.Contains(lines, "host all app all reject") {
		t.Errorf("the owner is not refused by name: %v", lines)
	}
	reader := false
	for _, line := range lines {
		reader = reader || (strings.Contains(line, "excalibase_reader") && strings.HasSuffix(line, "scram-sha-256"))
	}
	if !reader {
		t.Errorf("the read-only login is not admitted: %v", lines)
	}
}

// A promoted cluster is the same cluster with the replica switch off and the owner's and app's password
// logins back: CloudNativePG promotes it on the switch alone, and nothing about the bootstrap changes.
func TestBuildReadReplicaCluster_PromotedSwitchesTheReplicaOffAndRestoresTheLogins(t *testing.T) {
	opts := replicaOpts()
	opts.Promoted = true
	obj, err := BuildReadReplicaCluster(opts)
	if err != nil {
		t.Fatalf("BuildReadReplicaCluster: %v", err)
	}
	spec := replicaSpec(t, obj)
	replica := spec["replica"].(map[string]interface{})
	if replica["enabled"] != false || replica["source"] != replicaTestSource {
		t.Errorf("replica block: %v", replica)
	}
	if base := spec["bootstrap"].(map[string]interface{})["pg_basebackup"].(map[string]interface{}); base["source"] != replicaTestSource {
		t.Errorf("the bootstrap changed: %v", base)
	}
	lines, _, _ := clusterPgHBA(obj)
	for _, line := range lines {
		if strings.HasSuffix(line, " all reject") && strings.Contains(line, " app ") {
			t.Errorf("a promoted database still rejects its app login: %q", line)
		}
	}
	if !slices.ContainsFunc(lines, func(line string) bool {
		return strings.Contains(line, " app ") && strings.HasSuffix(line, "scram-sha-256")
	}) {
		t.Errorf("a promoted database has no password line for its app login: %v", lines)
	}
	replicaObj, _ := BuildReadReplicaCluster(replicaOpts())
	replicaLines, _, _ := clusterPgHBA(replicaObj)
	if slices.Equal(lines, replicaLines) {
		t.Error("promoted and streaming clusters render the same logins")
	}
}
