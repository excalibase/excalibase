package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// EXC-1244: a database held read-only for its disk takes writes again once the disk is grown, with no
// one else doing anything.

// withGrowableDisk lets the guard's own project be grown on a Standard plan.
func (l *mysqlGuardLab) withGrowableDisk() *ProvisioningService {
	l.t.Helper()
	svc := l.guard.projects
	svc.factory = provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(l.mock, ""), provisioner.NewMySQLProvisioner(l.mock))
	orgs := fakestore.NewOrgs()
	orgs.AddOrg(l.inst.OrgID, domain.Standard)
	svc.SetOrgStore(orgs)
	stored, err := svc.store.FindByProjectID(l.inst.ProjectID)
	if err != nil {
		l.t.Fatal(err)
	}
	stored.Tier = domain.Standard
	if err := svc.store.Update(stored); err != nil {
		l.t.Fatal(err)
	}
	return svc
}

func (l *mysqlGuardLab) holdAndGrow(svc *ProvisioningService) {
	l.t.Helper()
	l.look()
	l.look()
	if !l.held() {
		l.t.Fatal("not held")
	}
	if err := svc.ResizeStorage(context.Background(), l.inst.ProjectID, "20Gi"); err != nil {
		l.t.Fatalf("growing a held database: %v", err)
	}
	l.clock = l.clock.Add(guardHold)
}

func (l *mysqlGuardLab) wantWritesBack() {
	l.t.Helper()
	l.look()
	l.look()
	if l.held() {
		l.t.Fatal("still held after the disk was grown")
	}
	for _, user := range []string{"admin", "excalibase_app", "excalibase_runtime"} {
		if l.pods.did("GRANT ALL PRIVILEGES ON `app\\_db`.* TO '"+user+"'@'%'") != 1 {
			l.t.Errorf("%s did not get its rights back: %v", user, l.pods.ran)
		}
	}
	if l.notices.last().held {
		l.t.Error("the read-only notice was not closed")
	}
}

func TestGrowingAMySQLDiskGivesAHeldDatabaseItsWritesBack(t *testing.T) {
	lab := newMySQLGuardLab(t)
	svc := lab.withGrowableDisk()
	lab.pods.data = 5*gib + 1
	lab.holdAndGrow(svc)
	lab.wantWritesBack()
}

// A full volume stays held until the file system has really grown; the new claim alone is not room.
func TestGrowingAFullMySQLVolumeLiftsOnceTheFileSystemHasGrown(t *testing.T) {
	lab := newMySQLGuardLab(t)
	svc := lab.withGrowableDisk()
	lab.pods.data, lab.pods.free = 3*gib, gib/4
	lab.holdAndGrow(svc)
	lab.look()
	lab.look()
	if !lab.held() {
		t.Fatal("lifted before the volume had room")
	}
	lab.pods.free = 6 * gib
	lab.wantWritesBack()
}
