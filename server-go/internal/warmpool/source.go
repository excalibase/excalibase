package warmpool

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/logsafe"
)

// ClusterLister lists the CNPG Clusters of one namespace.
type ClusterLister interface {
	ListCRDs(ctx context.Context, gvr schema.GroupVersionResource, namespace string) ([]*unstructured.Unstructured, error)
}

// KubeSource finds the sleeping serverless databases: Clusters labelled
// k8s.ServerlessLabel that the pool fenced (they carry ProjectAnnotation). It
// reads per project namespace, the only place provisioning may read Clusters.
type KubeSource struct {
	clusters   ClusterLister
	namespaces func(ctx context.Context) ([]string, error)
	active     func(ctx context.Context) (map[string]bool, error)
	inspector  DiskInspector
}

var _ SleeperSource = (*KubeSource)(nil)

// NewKubeSource returns the sleeper source. active names the projects whose
// stored status is ACTIVE: any other (a pause, a deletion) belongs to its owner,
// and the pool leaves it alone.
func NewKubeSource(clusters ClusterLister, namespaces func(ctx context.Context) ([]string, error), active func(ctx context.Context) (map[string]bool, error), inspector DiskInspector) (*KubeSource, error) {
	if clusters == nil || namespaces == nil || active == nil || inspector == nil {
		return nil, errors.New("warmpool: the source needs a cluster lister, the project namespaces, the active projects and a disk inspector")
	}
	return &KubeSource{clusters: clusters, namespaces: namespaces, active: active, inspector: inspector}, nil
}

// Sleepers lists every sleeping serverless database with the server holding its
// disk. One that cannot be read fully is left out and logged, never guessed.
func (k *KubeSource) Sleepers(ctx context.Context) ([]Candidate, error) {
	namespaces, err := k.namespaces(ctx)
	if err != nil {
		return nil, fmt.Errorf("list project namespaces: %w", err)
	}
	active, err := k.active(ctx)
	if err != nil {
		return nil, fmt.Errorf("list active projects: %w", err)
	}
	var candidates []Candidate
	for _, namespace := range namespaces {
		clusters, err := k.clusters.ListCRDs(ctx, k8s.CNPGClusterGVR, namespace)
		if err != nil {
			return nil, fmt.Errorf("list clusters in %s: %w", namespace, err)
		}
		for _, cluster := range clusters {
			if !pooled(cluster) || !active[cluster.GetAnnotations()[ProjectAnnotation]] {
				continue
			}
			candidate, err := k.candidateOf(ctx, cluster)
			if err != nil {
				log.Printf("serverless warm pool: skip %s/%s: %v", logsafe.Value(namespace), logsafe.Value(cluster.GetName()), err)
				continue
			}
			candidates = append(candidates, candidate)
		}
	}
	return candidates, nil
}

// pooled: a serverless Cluster the pool put to sleep.
func pooled(cluster *unstructured.Unstructured) bool {
	return k8s.ClusterWarmFenced(cluster) &&
		cluster.GetAnnotations()[ProjectAnnotation] != ""
}

func (k *KubeSource) candidateOf(ctx context.Context, cluster *unstructured.Unstructured) (Candidate, error) {
	db, err := databaseOf(cluster)
	if err != nil {
		return Candidate{}, err
	}
	node, err := k.inspector.DiskNode(ctx, db.Disk())
	if err != nil {
		return Candidate{}, err
	}
	idle, _ := time.Parse(time.RFC3339, cluster.GetAnnotations()[AsleepSinceAnnotation])
	return Candidate{DB: db, Sleeper: Sleeper{
		Disk: db.Disk(), Node: node, CPUMilli: db.Sold.CPUMilli, MemBytes: db.Sold.MemBytes,
		Warm: cluster.GetAnnotations()[hibernationAnnotation] != "on", IdleSince: idle,
	}}, nil
}

// databaseOf is the one-instance database a pooled Cluster describes: its
// project (ProjectAnnotation), its primary's pod and disk, and its sold size.
func databaseOf(cluster *unstructured.Unstructured) (Database, error) {
	instances, _, _ := unstructured.NestedInt64(cluster.Object, "spec", "instances")
	if instances != 1 {
		return Database{}, fmt.Errorf("the pool keeps one-instance databases only, this one has %d", instances)
	}
	sold, err := soldSizeOf(cluster)
	if err != nil {
		return Database{}, err
	}
	db := Database{
		ProjectID: cluster.GetAnnotations()[ProjectAnnotation], Namespace: cluster.GetNamespace(),
		Cluster: cluster.GetName(), Pod: ClusterDisk(cluster).PVC, Sold: sold,
	}
	if err := db.validate(); err != nil {
		return Database{}, err
	}
	return db, nil
}

// soldSizeOf is the Cluster's resource limits: what every pod CNPG creates for
// it runs at, and what an awake database must hold.
func soldSizeOf(cluster *unstructured.Unstructured) (Size, error) {
	limits, _, _ := unstructured.NestedStringMap(cluster.Object, "spec", "resources", "limits")
	cpu, cpuErr := resource.ParseQuantity(limits["cpu"])
	mem, memErr := resource.ParseQuantity(limits["memory"])
	if cpuErr != nil || memErr != nil {
		return Size{}, fmt.Errorf("the cluster names no CPU and memory limits: %v", limits)
	}
	return Size{CPUMilli: cpu.MilliValue(), MemBytes: mem.Value()}, nil
}
