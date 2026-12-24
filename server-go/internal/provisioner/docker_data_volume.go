package provisioner

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// EXC-1273: a new database keeps its data in a volume the platform names. A container removed by hand
// (a prune, docker rm -v) then leaves the data behind under a known name, instead of an anonymous volume
// nothing refers to. Containers made earlier keep the anonymous volume they have.

// PostgresDataMount is where the official postgres image of every major in the catalogue keeps its data.
const PostgresDataMount = "/var/lib/postgresql/data"

// dataVolumeLabel marks the volume that holds a database's data: removing the database's container
// through the platform removes it too, and no other named volume.
const (
	dataVolumeLabel    = "excalibase.data"
	dataVolumeDatabase = "database"
)

// DataVolumeNames are the two names a project's database data is kept under. A major upgrade holds the old
// database while the new one loads, so there are two; no other step holds more than one.
func DataVolumeNames(projectID string) [2]string {
	name := MySQLVolumePrefix + strings.TrimPrefix(DatabaseContainerName(projectID), "excalibase-") + "-data"
	return [2]string{name, name + "-b"}
}

// DataVolumes is what an engine client offers to keep a database's data in a named volume.
type DataVolumes interface {
	CreateDataVolume(ctx context.Context, name, projectID string) error
	VolumeLabels(ctx context.Context, name string) (map[string]string, error)
	RemoveVolume(ctx context.Context, name string) error
	// RemoveContainerKeepingData removes the container and leaves its named volume.
	RemoveContainerKeepingData(ctx context.Context, id string) error
}

var _ DataVolumes = (*RealDockerClient)(nil)

// ErrDataVolumesTaken refuses a new database while both of the project's data volumes hold something.
var ErrDataVolumesTaken = errors.New("both data volumes of the project are in use; neither is written over")

// ExistingDataVolumes are the project's data volumes the engine holds.
func ExistingDataVolumes(ctx context.Context, docker DockerClient, projectID string) ([]string, error) {
	volumes, ok := docker.(DataVolumes)
	if !ok {
		return nil, nil
	}
	var existing []string
	for _, name := range DataVolumeNames(projectID) {
		_, err := volumes.VolumeLabels(ctx, name)
		switch {
		case err == nil:
			existing = append(existing, name)
		case !errors.Is(err, ErrVolumeNotFound):
			return nil, fmt.Errorf("read the data volume %s: %w", name, err)
		}
	}
	return existing, nil
}

// CreateOnNewDataVolume creates the database container spec describes, its data in a volume that did not
// exist: an earlier database's data is never taken over.
func CreateOnNewDataVolume(ctx context.Context, docker DockerClient, spec ContainerSpec) (string, error) {
	volumes, ok := docker.(DataVolumes)
	if !ok {
		return docker.CreateContainerSpec(ctx, spec)
	}
	existing, err := ExistingDataVolumes(ctx, docker, spec.Project)
	if err != nil {
		return "", err
	}
	names := DataVolumeNames(spec.Project)
	if len(existing) == len(names) {
		return "", fmt.Errorf("%w: %s", ErrDataVolumesTaken, strings.Join(existing, ", "))
	}
	spec.DataVolumeName = names[0]
	if len(existing) == 1 && existing[0] == names[0] {
		spec.DataVolumeName = names[1]
	}
	if err := volumes.CreateDataVolume(ctx, spec.DataVolumeName, spec.Project); err != nil {
		return "", err
	}
	id, err := docker.CreateContainerSpec(ctx, spec)
	if err != nil {
		// Nothing was written to it: leaving it would take one of the two names for good.
		return "", errors.Join(err, volumes.RemoveVolume(context.WithoutCancel(ctx), spec.DataVolumeName))
	}
	return id, nil
}

// RemoveDataVolumes removes both of a project's data volumes, also one whose container is long gone.
func RemoveDataVolumes(ctx context.Context, docker DockerClient, projectID string) error {
	volumes, ok := docker.(DataVolumes)
	if !ok {
		return nil
	}
	var problems []error
	for _, name := range DataVolumeNames(projectID) {
		problems = append(problems, volumes.RemoveVolume(ctx, name))
	}
	return errors.Join(problems...)
}
