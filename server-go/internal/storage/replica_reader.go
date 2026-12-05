package storage

import (
	"sort"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// ReplicaReader finds the read replicas that stream from a source project (EXC-956). A store that
// does not hold replicas does not implement it, and a source then has none.
type ReplicaReader interface {
	// FindReplicasOf lists the replicas of the source, whatever their status, ordered by project id.
	FindReplicasOf(sourceProjectID string) ([]*domain.DatabaseInstance, error)
}

// ReplicasOf picks the replicas of a source out of instances keyed by project id, for the stores that
// hold every instance in memory.
func ReplicasOf(instances map[string]*domain.DatabaseInstance, sourceProjectID string) []*domain.DatabaseInstance {
	replicas := []*domain.DatabaseInstance{}
	for _, inst := range instances {
		if inst.IsReadReplica() && inst.SourceProjectID == sourceProjectID {
			replicas = append(replicas, inst)
		}
	}
	sort.Slice(replicas, func(i, j int) bool { return replicas[i].ProjectID < replicas[j].ProjectID })
	return replicas
}

// ContainerInstanceFinder reads one database row by its project id; a project with no row is (nil, nil)
// or an error, as the store reports it.
type ContainerInstanceFinder interface {
	FindByProjectID(projectID string) (*domain.DatabaseInstance, error)
}
