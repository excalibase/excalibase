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
	inspector  DiskInspector
}

var _ SleeperSource = (*KubeSource)(nil)

// NewKubeSource returns the sleeper source.
func NewKubeSource(clusters ClusterLister, namespaces func(ctx context.Context) ([]string, error), inspector DiskInspector) (*KubeSource, error) {
	if clusters == nil || namespaces == nil || inspector == nil {
		return nil, errors.New("warmpool: the source needs a cluster lister, the project namespaces and a disk inspector")
	}
	return &KubeSource{clusters: clusters, namespaces: namespaces, inspector: inspector}, nil
}

// Sleepers lists every sleeping serverless database with the server holding its
// disk. One that cannot be read fully is left out and logged, never guessed.
func (k *KubeSource) Sleepers(ctx context.Context) ([]Candidate, error) {
	namespaces, err := k.namespaces(ctx)
	if err != nil {
		return nil, fmt.Errorf("list project namespaces: %w", err)
	}
	var candidates []Candidate
	for _, namespace := range namespaces {
		clusters, err := k.clusters.ListCRDs(ctx, k8s.CNPGClusterGVR, namespace)
		if err != nil {
			return nil, fmt.Errorf("list clusters in %s: %w", namespace, err)
		}
		for _, cluster := range clusters {
			if !pooled(cluster) {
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
	return cluster.GetLabels()[k8s.ServerlessLabel] == "true" && k8s.ClusterFenced(cluster) &&
		cluster.GetAnnotations()[ProjectAnnotation] != ""
}

func (k *KubeSource) candidateOf(ctx context.Context, cluster *unstructured.Unstructured) (Candidate, error) {
	instances, _, _ := unstructured.NestedInt64(cluster.Object, "spec", "instances")
	if instances != 1 {
		return Candidate{}, fmt.Errorf("the pool keeps one-instance databases only, this one has %d", instances)
	}
	sold, err := soldSizeOf(cluster)
	if err != nil {
		return Candidate{}, err
	}
	db := Database{
		ProjectID: cluster.GetAnnotations()[ProjectAnnotation], Namespace: cluster.GetNamespace(),
		Cluster: cluster.GetName(), Pod: cluster.GetName() + "-1", Sold: sold,
	}
	if primary, _, _ := unstructured.NestedString(cluster.Object, "status", "currentPrimary"); primary != "" {
		db.Pod = primary
	}
	if err := db.validate(); err != nil {
		return Candidate{}, err
	}
	node, err := k.inspector.DiskNode(ctx, db.Disk())
	if err != nil {
		return Candidate{}, err
	}
	idle, _ := time.Parse(time.RFC3339, cluster.GetAnnotations()[AsleepSinceAnnotation])
	return Candidate{DB: db, Sleeper: Sleeper{
		Disk: db.Disk(), Node: node, CPUMilli: sold.CPUMilli, MemBytes: sold.MemBytes,
		Warm: cluster.GetAnnotations()[hibernationAnnotation] != "on", IdleSince: idle,
	}}, nil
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
