package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

var standingNow = time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) string { return standingNow.Add(-d).Format(time.RFC3339) }

func flexAgo(d time.Duration) *domain.FlexTime { return &domain.FlexTime{Time: standingNow.Add(-d)} }

func standingProject(id string) *domain.DatabaseInstance {
	on := true
	return &domain.DatabaseInstance{ProjectID: id, Namespace: "ns-" + id, Status: "ACTIVE", DBType: domain.PostgreSQL,
		DeploymentMode: domain.ModeK8s, BackupEnabled: &on, BackupSchedule: "0 2 * * *", CreatedAt: flexAgo(30 * 24 * time.Hour)}
}

func standingService(adapter *fakeAdapter) (*BackupService, *fakestore.Instances) {
	store := fakestore.NewInstances()
	svc := NewBackupServiceWithAdapters(store, map[domain.DeploymentMode]BackupAdapter{domain.ModeK8s: adapter, domain.ModeDocker: adapter}, "")
	svc.SetStandingSources(nil, nil, func() time.Time { return standingNow })
	return svc, store
}

func failedAt(d time.Duration) BackupRef {
	return BackupRef{ID: "f", Status: backupStatusFailed, StartedAt: ago(d), Error: "cannot proceed with the backup"}
}

func doneAt(d time.Duration) BackupRef {
	return BackupRef{ID: "d", Status: backupStatusCompleted, StartedAt: ago(d), FinishedAt: ago(d)}
}

func TestBackupStandingByWhatTheBackupsSay(t *testing.T) {
	day := 24 * time.Hour
	long := make([]BackupRef, 0, 5001)
	for range 5000 {
		long = append(long, failedAt(2*day))
	}
	long = append(long, doneAt(time.Hour))
	running := func(d time.Duration) BackupRef { return BackupRef{Status: backupStatusInProgress, StartedAt: ago(d)} }
	cases := []struct {
		name string
		edit func(*domain.DatabaseInstance)
		refs []BackupRef
		want BackupStanding
	}{
		{"every backup failed", nil, []BackupRef{failedAt(34 * time.Hour), failedAt(10 * time.Hour)}, BackupOverdue},
		{"no backup at all", nil, nil, BackupOverdue},
		{"the last one that finished is too old", nil, []BackupRef{doneAt(26 * time.Hour), failedAt(10 * time.Hour)}, BackupOverdue},
		{"yesterday's run finished a day ago and a few minutes", nil, []BackupRef{doneAt(day + 30*time.Minute)}, BackupCurrent},
		{"a backup finished today", nil, []BackupRef{failedAt(34 * time.Hour), doneAt(10 * time.Hour)}, BackupCurrent},
		{"a very long list", nil, long, BackupCurrent},
		{"a backup runs right now", nil, []BackupRef{failedAt(30 * time.Hour), running(time.Minute)}, BackupStandingUnknown},
		{"a backup that has run for two days is no excuse", nil, []BackupRef{running(2 * day)}, BackupOverdue},
		{"younger than a day", func(i *domain.DatabaseInstance) { i.CreatedAt = flexAgo(20 * time.Hour) }, []BackupRef{failedAt(10 * time.Hour)}, BackupStandingUnknown},
		{"resumed a short while ago", func(i *domain.DatabaseInstance) { i.LastActiveAt = flexAgo(time.Hour) }, []BackupRef{doneAt(5 * day)}, BackupStandingUnknown},
		{"paused", func(i *domain.DatabaseInstance) { i.Status = "PAUSED" }, nil, BackupStandingUnknown},
		{"being restored", func(i *domain.DatabaseInstance) { i.Status = "RESTORING" }, nil, BackupStandingUnknown},
		{"backups off", func(i *domain.DatabaseInstance) { i.BackupEnabled = nil }, nil, BackupStandingUnknown},
		{"no database", func(i *domain.DatabaseInstance) { i.NoDatabase = true }, nil, BackupStandingUnknown},
		{"a weekly schedule not yet due", func(i *domain.DatabaseInstance) { i.BackupSchedule = "0 2 * * 0" }, []BackupRef{doneAt(2 * day)}, BackupCurrent},
		{"a weekly schedule that missed its week", func(i *domain.DatabaseInstance) { i.BackupSchedule = "0 2 * * 0" }, []BackupRef{doneAt(9 * day)}, BackupOverdue},
		{"a schedule nobody can read counts as nightly", func(i *domain.DatabaseInstance) { i.BackupSchedule = "often" }, []BackupRef{doneAt(2 * day)}, BackupOverdue},
		{"MySQL", func(i *domain.DatabaseInstance) { i.DBType = domain.MySQL }, []BackupRef{failedAt(10 * time.Hour)}, BackupOverdue},
		{"DocumentDB", func(i *domain.DatabaseInstance) { i.DocumentDB = true }, nil, BackupOverdue},
		{"single host", func(i *domain.DatabaseInstance) { i.DeploymentMode = domain.ModeDocker }, nil, BackupOverdue},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			adapter := &fakeAdapter{listResult: tc.refs}
			svc, _ := standingService(adapter)
			svc.RegisterEngineAdapter(domain.ModeK8s, domain.MySQL, adapter)
			inst := standingProject("p1")
			if tc.edit != nil {
				tc.edit(inst)
			}
			got, err := svc.Standing(context.Background(), inst)
			if err != nil || got != tc.want {
				t.Fatalf("standing = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestBackupStandingOfAListThatCannotBeReadIsAnError(t *testing.T) {
	svc, _ := standingService(&fakeAdapter{listErr: errors.New("store unreachable")})
	got, err := svc.Standing(context.Background(), standingProject("p1"))
	if err == nil || got != BackupStandingUnknown {
		t.Fatalf("standing = %q, %v; want unknown with the error", got, err)
	}
}

func TestBackupStandingLooksAtTheClusterAndTheSchedule(t *testing.T) {
	cases := []struct {
		name     string
		since    time.Time
		asleep   bool
		lookErr  error
		schedule *domain.BackupSchedule
		want     BackupStanding
		wantErr  bool
	}{
		{name: "asleep", asleep: true, want: BackupStandingUnknown},
		{name: "woke, or was added, an hour ago", since: standingNow.Add(-time.Hour), want: BackupStandingUnknown},
		{name: "awake for a week", since: standingNow.Add(-7 * 24 * time.Hour), want: BackupOverdue},
		{name: "cluster cannot be read", lookErr: errors.New("refused"), want: BackupStandingUnknown, wantErr: true},
		{name: "its own weekly schedule", schedule: &domain.BackupSchedule{Cron: "0 2 * * 0", Enabled: true}, want: BackupCurrent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, _ := standingService(&fakeAdapter{listResult: []BackupRef{doneAt(48 * time.Hour)}})
			look := func(context.Context, *domain.DatabaseInstance) (time.Time, bool, error) {
				return tc.since, tc.asleep, tc.lookErr
			}
			schedules := func(context.Context, string) (*domain.BackupSchedule, error) { return tc.schedule, nil }
			svc.SetStandingSources(look, schedules, func() time.Time { return standingNow })
			got, err := svc.Standing(context.Background(), standingProject("p1"))
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Fatalf("standing = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

// Switched off is a choice; a schedule that is missing may be a fault, so it still counts as nightly.
func TestBackupStandingOfAScheduleSwitchedOff(t *testing.T) {
	off := &domain.BackupSchedule{Cron: "0 2 * * *"}
	for _, tc := range []struct {
		name   string
		mode   domain.DeploymentMode
		engine domain.DatabaseType
		own    *domain.BackupSchedule
		want   BackupStanding
	}{
		{"single host, switched off", domain.ModeDocker, domain.PostgreSQL, off, BackupNotOwed},
		{"single host, missing", domain.ModeDocker, domain.PostgreSQL, nil, BackupOverdue},
		{"single host's MySQL is backed up by its own sweep", domain.ModeDocker, domain.MySQL, off, BackupOverdue},
		{"on a cluster nobody can switch it off", domain.ModeK8s, domain.PostgreSQL, off, BackupOverdue},
	} {
		t.Run(tc.name, func(t *testing.T) {
			adapter := &fakeAdapter{listResult: []BackupRef{doneAt(72 * time.Hour)}}
			svc, _ := standingService(adapter)
			svc.RegisterEngineAdapter(domain.ModeDocker, domain.MySQL, adapter)
			svc.SetStandingSources(nil, func(context.Context, string) (*domain.BackupSchedule, error) { return tc.own, nil },
				func() time.Time { return standingNow })
			inst := standingProject("p1")
			inst.DeploymentMode, inst.DBType = tc.mode, tc.engine
			if got, err := svc.Standing(context.Background(), inst); err != nil || got != tc.want {
				t.Fatalf("standing = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestBackupStandingOfAScheduleThatCannotBeReadIsAnError(t *testing.T) {
	svc, _ := standingService(&fakeAdapter{})
	svc.SetStandingSources(nil, func(context.Context, string) (*domain.BackupSchedule, error) { return nil, errors.New("down") },
		func() time.Time { return standingNow })
	if _, err := svc.Standing(context.Background(), standingProject("p1")); err == nil {
		t.Fatal("want the error")
	}
}

func TestClusterRunsReadsSinceWhenTheDatabaseRuns(t *testing.T) {
	cluster := func(kind, condition string, annotations map[string]string) *unstructured.Unstructured {
		obj := &unstructured.Unstructured{Object: map[string]interface{}{"status": map[string]interface{}{"conditions": []interface{}{
			map[string]interface{}{"type": condition, "status": "True", "lastTransitionTime": ago(time.Hour)},
		}}}}
		obj.SetKind(kind)
		obj.SetAnnotations(annotations)
		return obj
	}
	for _, tc := range []struct {
		engine     domain.DatabaseType
		condition  string
		hibernated bool
	}{{domain.PostgreSQL, "Ready", false}, {domain.MySQL, "Available", false}, {domain.PostgreSQL, "Ready", true}} {
		t.Run(fmt.Sprintf("%s asleep=%v", tc.engine, tc.hibernated), func(t *testing.T) {
			client := k8s.NewMockClient()
			inst := standingProject("p1")
			inst.DBType = tc.engine
			inst.Infra = domain.NewInfraNames("p1")
			name := inst.Infra.PostgresCluster()
			if tc.engine == domain.MySQL {
				name = k8s.MySQLClusterName(inst.Infra)
			}
			annotations := map[string]string{}
			if tc.hibernated {
				annotations["cnpg.io/hibernation"] = "on"
			}
			client.CRDs[inst.Namespace+"/"+name] = cluster("Cluster", tc.condition, annotations)
			since, asleep, err := ClusterRuns(client)(context.Background(), inst)
			if err != nil || asleep != tc.hibernated || !since.Equal(standingNow.Add(-time.Hour)) {
				t.Fatalf("since %v asleep %v err %v", since, asleep, err)
			}
		})
	}
}

func TestClusterRunsOfASingleHostAsksNothingAndAnUnreadableClusterIsAnError(t *testing.T) {
	inst := standingProject("p1")
	inst.DeploymentMode = domain.ModeDocker
	if since, asleep, err := ClusterRuns(k8s.NewMockClient())(context.Background(), inst); err != nil || asleep || !since.IsZero() {
		t.Fatalf("single host: %v %v %v", since, asleep, err)
	}
	inst.DeploymentMode, inst.Infra = domain.ModeK8s, domain.NewInfraNames("p1")
	if _, _, err := ClusterRuns(k8s.NewMockClient())(context.Background(), inst); err == nil {
		t.Fatal("a cluster that cannot be read must be an error")
	}
}

type unreadableProjects struct{ *fakestore.Instances }

func (unreadableProjects) FindByProjectID(string) (*domain.DatabaseInstance, error) {
	return nil, errors.New("down")
}

func TestListBackupsOfAProjectThatCannotBeReadIsAnErrorNotNoBackups(t *testing.T) {
	svc := NewBackupServiceWithAdapters(unreadableProjects{fakestore.NewInstances()}, nil, "")
	if list, err := svc.ListBackups("p1"); err == nil {
		t.Fatalf("list = %v, want the error", list)
	}
}
