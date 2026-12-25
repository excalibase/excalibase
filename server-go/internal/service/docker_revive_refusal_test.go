package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// unstartableDocker is a removed database whose new container does not start.
type unstartableDocker struct{ removedDocker }

func (d *unstartableDocker) StartContainer(context.Context, string) error {
	return errors.New("the data directory is not usable")
}

// EXC-1273: a removed database that cannot be started from its volume is not replaced, and the refusal
// names the way out: a restore into a new project, and the volume that still holds the data.
func TestARefusedRestoreOfARemovedDatabaseNamesTheWayOut(t *testing.T) {
	volume := provisioner.DataVolumeNames("dk-1")[0]
	for _, status := range []domain.ProvisioningStage{domain.StatusActive, domain.StatusRestoring} {
		t.Run(string(status), func(t *testing.T) {
			f := newInPlaceFixture(t)
			f.adapter.SetDockerClient(&unstartableDocker{removedDocker{f.dc}})
			f.adapter.SetRestorePlanSource(dockerPlan{})
			f.inst.Namespace, f.inst.PostgresVersion, f.inst.Status = "removed", "17", string(status)
			_ = f.dc.CreateDataVolume(context.Background(), volume, "dk-1")
			restore := &InPlaceRestore{instances: f.adapter.instances}

			_, err := restore.databaseToReplace(context.Background(), f.adapter, f.inst)

			var refused *InPlaceRestoreError
			if !errors.As(err, &refused) {
				t.Fatalf("got %v", err)
			}
			for _, want := range []string{"Nothing was changed", "restore into a new project", "excalibase-vol-<project id>-postgres-data."} {
				if !strings.Contains(refused.Public, want) {
					t.Errorf("%q is missing %q", refused.Public, want)
				}
			}
			if _, kept := f.dc.owners[volume]; !kept {
				t.Fatal("the data volume was removed")
			}
		})
	}
}

// A customer reads this through the text scrubber, which takes anything holding a project id of this shape
// for an internal namespace: the volume has to be named in words it leaves alone.
func TestTheVolumeNameSurvivesTheTextScrubber(t *testing.T) {
	names := provisioner.DataVolumeNames("proj-zurvr1")
	said := refusalWords(newRemovedDatabaseError("proj-zurvr1", names[:], errors.New("no start")), RestoreNotStarted)

	if got := domain.ScrubClusterText(said, "4f9c2e"); got != said {
		t.Fatalf("the customer reads %q", got)
	}
	for _, want := range []string{"excalibase-vol-<project id>-postgres-data ", "excalibase-vol-<project id>-postgres-data-b."} {
		if !strings.Contains(said, want) {
			t.Errorf("%q is missing %q", said, want)
		}
	}
}
