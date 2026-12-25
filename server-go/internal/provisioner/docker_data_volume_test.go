package provisioner

import (
	"context"
	"errors"
	"strconv"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

func (f *fakeEngine) CreateDataVolume(ctx context.Context, name, projectID string) error {
	return f.CreateVolume(ctx, name, projectID)
}

// EXC-1273: every new database keeps its data in a volume the platform names, never an anonymous one.
func TestANewDatabaseKeepsItsDataInANamedVolume(t *testing.T) {
	for name, documentDB := range map[string]bool{"postgres": false, "documentdb": true} {
		t.Run(name, func(t *testing.T) {
			engine := newFakeEngine()
			req := domain.ProvisioningRequest{ProjectName: "shop-1a2b", DBType: domain.PostgreSQL, PostgresVersion: "17", DocumentDB: documentDB}
			if _, err := NewDockerPostgreSQLProvisioner(engine).Provision(context.Background(), req, testTier, func(domain.ProvisioningStage) {}); err != nil {
				t.Fatal(err)
			}
			spec := engine.specs[DatabaseContainerName(req.ProjectName)]
			want := PostgresDataMount
			if documentDB {
				want = documentDBDataVolume
			}
			if spec.DataVolumeName != DataVolumeNames(req.ProjectName)[0] || spec.DataVolume != want || spec.Project != req.ProjectName {
				t.Fatalf("volume %q at %q for project %q", spec.DataVolumeName, spec.DataVolume, spec.Project)
			}
		})
	}
}

// A delete removes the data also when the container was removed by hand before it.
func TestDeprovisionRemovesBothDataVolumes(t *testing.T) {
	engine := newFakeEngine()
	for _, name := range DataVolumeNames("shop-1a2b") {
		engine.volumes[name] = true
	}
	err := NewDockerPostgreSQLProvisioner(engine).Deprovision(context.Background(), DatabaseContainerName("shop-1a2b"), "shop-1a2b")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range DataVolumeNames("shop-1a2b") {
		if engine.volumes[name] {
			t.Errorf("%s is left behind", name)
		}
	}
}

func TestBothDataVolumesTakenRefusesANewDatabase(t *testing.T) {
	engine := newFakeEngine()
	for _, name := range DataVolumeNames("shop-1a2b") {
		engine.volumes[name] = true
	}
	spec := ContainerSpec{Name: "excalibase-pg-shop-1a2b", Project: "shop-1a2b", DataVolume: PostgresDataMount}
	if _, err := CreateOnNewDataVolume(context.Background(), engine, spec); !errors.Is(err, ErrDataVolumesTaken) {
		t.Fatalf("got %v", err)
	}
}

// The image of Postgres 18 keeps its data in another directory: a major added without moving the mount
// would leave its data in an anonymous volume again.
func TestEveryCatalogueMajorKeepsItsDataWhereTheVolumeIsMounted(t *testing.T) {
	for _, major := range config.PostgresMajors() {
		number, err := strconv.Atoi(major)
		if err != nil || number >= 18 {
			t.Errorf("major %s: check the image's data directory against PostgresDataMount", major)
		}
	}
}
