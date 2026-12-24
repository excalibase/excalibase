package service

import (
	"context"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// AskedDisks is what the platform's record says every database asks of the
// servers' disks, for the room check to count what no claim shows yet
// (EXC-1191). One read of the store, however many projects there are.
func (s *ProvisioningService) AskedDisks(_ context.Context) ([]k8s.AskedDisk, error) {
	instances, err := s.store.FindAll()
	if err != nil {
		return nil, err
	}
	return askedDisksOf(s, instances), nil
}

func askedDisksOf(s *ProvisioningService, instances []*domain.DatabaseInstance) []k8s.AskedDisk {
	var disks []k8s.AskedDisk
	for _, inst := range instances {
		if inst.NoDatabase || inst.DeploymentMode == domain.ModeDocker || inst.StorageSize == "" ||
			inst.Status == string(domain.StageFailed) || domain.IsDeletionStatus(inst.Status) {
			continue
		}
		size, err := resource.ParseQuantity(inst.StorageSize)
		if err != nil {
			continue
		}
		copies := 0
		// Only a database being built, restored or running can be waiting for a volume.
		if mayAwaitVolumes(inst) {
			copies = 1
			if inst.Copies != nil {
				copies = *inst.Copies
			}
		}
		disks = append(disks, k8s.AskedDisk{
			Namespace: inst.Namespace,
			Cluster:   k8s.AskedCluster(inst.Infra.PostgresCluster(), k8s.MySQLClusterName(inst.Infra), inst.DBType == domain.MySQL),
			Class:     s.databaseClass(inst, nil), Bytes: size.Value(), Copies: copies, NewBytes: newVolume(inst, size),
			Building: inst.Status == string(domain.StatusProvisioning),
		})
	}
	return disks
}

// volumeSize is the volume a new database gets for a plan disk: a Postgres one has room above it
// (EXC-1260). A size nothing can read is left for the check that parses it to refuse.
func volumeSize(dbType domain.DatabaseType, planDisk string) string {
	if dbType == domain.MySQL {
		return planDisk
	}
	room, err := config.DiskRoom(planDisk)
	if err != nil {
		return planDisk
	}
	volume := resource.MustParse(planDisk)
	volume.Add(room)
	return volume.String()
}

// newVolume is the volume a database not yet made gets for its recorded disk. Which of the running ones
// have the room their claims say, so no cluster is read here.
func newVolume(inst *domain.DatabaseInstance, disk resource.Quantity) int64 {
	volume, err := resource.ParseQuantity(volumeSize(inst.DBType, inst.StorageSize))
	if err != nil {
		return disk.Value()
	}
	return volume.Value()
}

// mayAwaitVolumes is whether copies of the database may still be without a volume. A restore that stopped
// makes none, so it holds no room.
func mayAwaitVolumes(inst *domain.DatabaseInstance) bool {
	if inst.Status == string(domain.StatusRestoring) {
		return inst.CurrentStep != domain.RestoreStepRestoreStopped
	}
	return inst.Status == string(domain.StatusActive) || domain.IsBuildingStatus(inst.Status)
}
