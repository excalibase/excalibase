package warmpool

import (
	"context"
	"errors"
	"fmt"
	"log"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/logsafe"
)

// ServerlessProject is an ACTIVE project's database names.
type ServerlessProject struct {
	ProjectID     string
	Namespace     string
	Cluster       string
	PublicService string
}

// ServerlessProjects is what the control plane knows of its projects: those
// ACTIVE, and the ids of those it holds in a status that will change (upgrading,
// restoring, resuming, failed, ...). A held project keeps its route; only a
// project that is gone or paused loses it.
type ServerlessProjects struct {
	Active []ServerlessProject
	Held   []string
}

// PublicServiceReader reads where a public Service points.
type PublicServiceReader interface {
	PublicDBServiceRoute(ctx context.Context, namespace, service string) (k8s.PublicDBRoute, error)
}

// KubeServerless lists the serverless databases of ACTIVE projects from their
// Clusters and public Services.
type KubeServerless struct {
	projects func(ctx context.Context) (ServerlessProjects, error)
	clusters ClusterReader
	services PublicServiceReader
}

var _ ServerlessSource = (*KubeServerless)(nil)

// NewKubeServerless returns the source.
func NewKubeServerless(projects func(ctx context.Context) (ServerlessProjects, error), clusters ClusterReader, services PublicServiceReader) (*KubeServerless, error) {
	if projects == nil || clusters == nil || services == nil {
		return nil, errors.New("warmpool: the serverless source needs the projects, clusters and Services")
	}
	return &KubeServerless{projects: projects, clusters: clusters, services: services}, nil
}

// Serverless lists them; one that cannot be read is logged and named skipped.
func (k *KubeServerless) Serverless(ctx context.Context) (ServerlessList, error) {
	projects, err := k.projects(ctx)
	if err != nil {
		return ServerlessList{}, fmt.Errorf("list active projects: %w", err)
	}
	list := ServerlessList{Skipped: map[string]bool{}}
	for _, id := range projects.Held {
		list.Skipped[id] = true
	}
	for _, project := range projects.Active {
		db, serverless, err := k.read(ctx, project)
		if err != nil {
			log.Printf("serverless sleep: skip %s: %v", logsafe.Value(project.ProjectID), err)
			list.Skipped[project.ProjectID] = true
			continue
		}
		if serverless {
			list.DBs = append(list.DBs, db)
		}
	}
	return list, nil
}

func (k *KubeServerless) read(ctx context.Context, project ServerlessProject) (ServerlessDB, bool, error) {
	cluster, err := k.clusters.GetCRD(ctx, k8s.CNPGClusterGVR, project.Namespace, project.Cluster)
	if err != nil {
		return ServerlessDB{}, false, err
	}
	if cluster.GetLabels()[k8s.ServerlessLabel] != "true" {
		return ServerlessDB{}, false, nil
	}
	db, err := serverlessDatabase(project, cluster)
	if err != nil {
		return ServerlessDB{}, false, err
	}
	public, err := k.services.PublicDBServiceRoute(ctx, project.Namespace, project.PublicService)
	if err != nil || !public.Exists {
		return ServerlessDB{}, false, err
	}
	return ServerlessDB{
		DB: db, Asleep: k8s.ClusterWarmFenced(cluster), Service: project.PublicService, Port: public.Port, WakerNode: public.WakerNode,
	}, true, nil
}

func serverlessDatabase(project ServerlessProject, cluster *unstructured.Unstructured) (Database, error) {
	instances, _, _ := unstructured.NestedInt64(cluster.Object, "spec", "instances")
	if instances != 1 {
		return Database{}, fmt.Errorf("the pool keeps one-instance databases only, this one has %d", instances)
	}
	sold, err := soldSizeOf(cluster)
	if err != nil {
		return Database{}, err
	}
	db := Database{ProjectID: project.ProjectID, Namespace: project.Namespace, Cluster: project.Cluster, Pod: ClusterDisk(cluster).PVC, Sold: sold}
	return db, db.validate()
}
