package duework

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type fakeSchedules struct {
	sched *domain.BackupSchedule
	err   error
}

func (f fakeSchedules) GetSchedule(context.Context, string) (*domain.BackupSchedule, error) {
	return f.sched, f.err
}

type fakeTrigger struct{ calls []string }

func (f *fakeTrigger) TriggerScheduledBackup(_ context.Context, projectID string) (map[string]interface{}, error) {
	f.calls = append(f.calls, projectID)
	return nil, nil
}

func backupHandlerFor(sched *domain.BackupSchedule, err error, trigger *fakeTrigger) Handler {
	return NewBackupHandler(BackupConfig{
		Schedules: fakeSchedules{sched, err}, Backups: trigger,
		Now: func() time.Time { return clock }, Timeout: time.Minute,
	})
}

func TestABackupRowWithoutAnEnabledScheduleIsDeletedAndNothingRuns(t *testing.T) {
	for name, sched := range map[string]*domain.BackupSchedule{
		"deleted":  nil,
		"disabled": {ProjectID: "p", Cron: "0 * * * *", Enabled: false},
	} {
		trigger := &fakeTrigger{}
		out := backupHandlerFor(sched, nil, trigger).Handle(context.Background(), row(storage.DueBackup, "p", 1))
		if !out.Delete || out.Then != nil || len(trigger.calls) != 0 {
			t.Fatalf("%s: outcome %+v calls %v", name, out, trigger.calls)
		}
	}
}

func TestABackupRowRearmsAtTheNextFireAndBacksUpOnlyAfterTheRowIsSettled(t *testing.T) {
	trigger := &fakeTrigger{}
	out := backupHandlerFor(&domain.BackupSchedule{ProjectID: "p", Cron: "30 * * * *", Enabled: true}, nil, trigger).
		Handle(context.Background(), row(storage.DueBackup, "p", 1))
	if want := time.Date(2026, 12, 3, 10, 30, 0, 0, time.UTC); !out.Next.Equal(want) || out.Then == nil || out.Err != nil {
		t.Fatalf("outcome %+v, want next %v and a backup to run after settling", out, want)
	}
	if len(trigger.calls) != 0 {
		t.Fatal("the backup ran inside Handle, before the row was re-armed")
	}
	out.Then(context.Background())
	if len(trigger.calls) != 1 || trigger.calls[0] != "p" {
		t.Fatalf("calls %v", trigger.calls)
	}
}

func TestABackupScheduleThatCannotBeReadOrParsedIsAFailureNotASkippedFire(t *testing.T) {
	trigger := &fakeTrigger{}
	if out := backupHandlerFor(nil, errors.New("db down"), trigger).Handle(context.Background(), row(storage.DueBackup, "p", 1)); out.Err == nil {
		t.Fatalf("read error hidden: %+v", out)
	}
	bad := &domain.BackupSchedule{ProjectID: "p", Cron: "not a cron", Enabled: true}
	if out := backupHandlerFor(bad, nil, trigger).Handle(context.Background(), row(storage.DueBackup, "p", 1)); out.Err == nil || out.Delete {
		t.Fatalf("bad spec: %+v", out)
	}
}

func TestTheDispatcherSettlesTheRowBeforeItRunsTheFollowUp(t *testing.T) {
	store := newFakeStore(row("k", "p", 1))
	var settledWhenRun bool
	d := newDispatcher(store, map[string]Handler{"k": handlerFunc(func(context.Context, storage.DueWork) Outcome {
		return Outcome{Next: clock.Add(time.Hour), Then: func(context.Context) {
			done, _, _, _ := store.snapshot()
			settledWhenRun = len(done) == 1
		}}
	})})
	d.Tick(context.Background())
	if !settledWhenRun {
		t.Fatal("the follow-up ran before the row was re-armed, so a crash would repeat the backup")
	}
}
