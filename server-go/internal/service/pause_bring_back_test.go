package service

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type returningPauser struct {
	fakePauser
	brought   string
	resumedAs string
}

func (p *returningPauser) BringBack(context.Context, *domain.DatabaseInstance, config.TierConfig) (string, error) {
	return p.brought, nil
}

func (p *returningPauser) Resume(_ context.Context, namespace, _ string) error {
	p.resumedAs = namespace
	return nil
}

type returnPlan struct{}

func (returnPlan) RestorePlan(context.Context, *domain.DatabaseInstance) (RestorePlan, error) {
	return RestorePlan{}, nil
}

// pausedSingleHostProject is a pause service over one paused single-host Postgres project.
func pausedSingleHostProject(t *testing.T, pauser provisioner.Pauser, log *[]string) (*PauseService, *storage.FileSystemStore) {
	t.Helper()
	store, _ := storage.NewFileSystemStore(t.TempDir())
	svc := NewPauseService(PauseServiceConfig{
		Instances: store, Backups: &scriptedBackups{configured: true, statuses: []string{"COMPLETED"}, log: log},
		Pausers: map[domain.DeploymentMode]provisioner.Pauser{domain.ModeDocker: pauser},
	})
	svc.SetDatabaseReturnPlans(returnPlan{})
	inst := &domain.DatabaseInstance{ProjectID: "shop-1a2b", OrgID: "org1", DBType: domain.PostgreSQL,
		DeploymentMode: domain.ModeDocker, Namespace: "old-id", Status: "PAUSED"}
	if err := store.Create(inst); err != nil {
		t.Fatal(err)
	}
	return svc, store
}

// EXC-1273: a resume sets a removed database container up again, then starts and records that one. The
// WAL not yet shipped went with the old container, so a new base backup is taken.
func TestResumeFollowsTheDatabaseItBroughtBack(t *testing.T) {
	for name, brought := range map[string]string{"brought back": "new-id", "still there": ""} {
		t.Run(name, func(t *testing.T) {
			log := []string{}
			pauser := &returningPauser{brought: brought}
			svc, store := pausedSingleHostProject(t, pauser, &log)
			if err := svc.Resume(context.Background(), "shop-1a2b"); err != nil {
				t.Fatalf("Resume: %v", err)
			}
			want, wantBackups := "old-id", 0
			if brought != "" {
				want, wantBackups = brought, 1
			}
			row, _ := store.FindByProjectID("shop-1a2b")
			if pauser.resumedAs != want || row.Namespace != want || row.Status != "ACTIVE" {
				t.Fatalf("resumed %q, row %q %q", pauser.resumedAs, row.Namespace, row.Status)
			}
			if slices.Contains(log, "backup") != (wantBackups > 0) {
				t.Fatalf("backups %v", log)
			}
		})
	}
}

type goneDataPauser struct{ returningPauser }

func (*goneDataPauser) BringBack(context.Context, *domain.DatabaseInstance, config.TierConfig) (string, error) {
	return "", domain.ErrDatabaseDataGone
}

// EXC-1288: with no data to start from, the project stays paused and says so, instead of being retried.
func TestResumeOfADatabaseWithNoDataStaysPaused(t *testing.T) {
	log := []string{}
	pauser := &goneDataPauser{}
	svc, store := pausedSingleHostProject(t, pauser, &log)
	err := svc.Resume(context.Background(), "shop-1a2b")
	if !errors.Is(err, domain.ErrDatabaseDataGone) {
		t.Fatalf("Resume: %v", err)
	}
	row, _ := store.FindByProjectID("shop-1a2b")
	if row.Status != "PAUSED" || row.FailureReason != domain.ErrDatabaseDataGone.Error() || pauser.resumedAs != "" {
		t.Fatalf("status %q reason %q resumed %q", row.Status, row.FailureReason, pauser.resumedAs)
	}
}

// EXC-1288: MySQL projects are brought back too.
func TestResumeBringsAMySQLDatabaseBack(t *testing.T) {
	store, _ := storage.NewFileSystemStore(t.TempDir())
	log := []string{}
	pauser := &returningPauser{brought: "excalibase-shop-1a2b-mysql"}
	svc := NewPauseService(PauseServiceConfig{
		Instances: store, Backups: &scriptedBackups{configured: true, statuses: []string{"COMPLETED"}, log: &log},
		EnginePausers: map[domain.DatabaseType]provisioner.Pauser{domain.MySQL: pauser},
	})
	svc.SetDatabaseReturnPlans(returnPlan{})
	if err := store.Create(&domain.DatabaseInstance{ProjectID: "shop-1a2b", OrgID: "org1", DBType: domain.MySQL,
		DeploymentMode: domain.ModeDocker, Namespace: "excalibase-shop-1a2b-mysql", Status: "PAUSED"}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Resume(context.Background(), "shop-1a2b"); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if !slices.Contains(log, "backup") {
		t.Fatalf("not brought back: %v", log)
	}
}

// EXC-1288: a project already stuck in RESUMING over a removed container gets out: ACTIVE when there is
// data to start from, PAUSED with the reason when there is none.
func TestTheStuckResumeSweepEndsAResumeOfARemovedDatabase(t *testing.T) {
	for want, pauser := range map[string]provisioner.Pauser{"ACTIVE": &returningPauser{brought: "new-id"}, "PAUSED": &goneDataPauser{}} {
		log := []string{}
		svc, store := pausedSingleHostProject(t, pauser, &log)
		row, _ := store.FindByProjectID("shop-1a2b")
		row.Status = string(domain.StatusResuming)
		row.FailureReason = ErrResumeRetrying.Error()
		if err := store.Update(row); err != nil {
			t.Fatal(err)
		}
		_ = svc.ResumeStuck(context.Background(), "shop-1a2b", func() error { return nil })
		if got, _ := store.FindByProjectID("shop-1a2b"); got.Status != want {
			t.Errorf("status %q reason %q, want %s", got.Status, got.FailureReason, want)
		}
	}
}

// EXC-1288: a refused resume changes nothing about a deletion the customer asked for, and does not tell them
// it was dropped.
func TestARefusedResumeKeepsARecordedDeletion(t *testing.T) {
	log := []string{}
	svc, store := pausedSingleHostProject(t, &goneDataPauser{}, &log)
	told := 0
	svc.OnDeletionDropped(func(context.Context, string) { told++ })
	row, _ := store.FindByProjectID("shop-1a2b")
	asked := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	row.PauseReason, row.DeletionScheduledAt, row.DeletionDeleteBackups = PauseReasonDeletion, &asked, true
	if err := store.Update(row); err != nil {
		t.Fatal(err)
	}
	if err := svc.Resume(context.Background(), "shop-1a2b"); !errors.Is(err, domain.ErrDatabaseDataGone) {
		t.Fatalf("Resume: %v", err)
	}
	got, _ := store.FindByProjectID("shop-1a2b")
	if !deletionRecorded(got) || !got.DeletionDeleteBackups || told != 0 {
		t.Fatalf("status %q reason %q scheduled %v backups %v told %d", got.Status, got.PauseReason, got.DeletionScheduledAt, got.DeletionDeleteBackups, told)
	}
}
