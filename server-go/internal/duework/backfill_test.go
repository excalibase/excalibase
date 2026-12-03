package duework

import (
	"context"
	"errors"
	"io"
	"log"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type seedStore struct {
	storage.DueWorkStore
	seeded map[string]time.Time
}

func (s *seedStore) SeedDueWork(_ context.Context, kind, project string, due, _ time.Time) error {
	s.seeded[kind+"/"+project] = due
	return nil
}

func backfillSources(projects []string, schedules []domain.BackupSchedule) Sources {
	return Sources{
		FunctionProjects: func(context.Context) ([]string, error) { return projects, nil },
		Schedules:        func(context.Context) ([]domain.BackupSchedule, error) { return schedules, nil },
	}
}

func TestBackfillSeedsEveryFunctionProjectAndEveryEnabledSchedule(t *testing.T) {
	store := &seedStore{seeded: map[string]time.Time{}}
	src := backfillSources([]string{"a", "b"}, []domain.BackupSchedule{
		{ProjectID: "a", Cron: "30 * * * *", Enabled: true},
		{ProjectID: "c", Cron: "0 3 * * *", Enabled: true},
	})
	if err := Backfill(context.Background(), store, src, clock, log.New(io.Discard, "", 0)); err != nil {
		t.Fatal(err)
	}
	want := map[string]time.Time{
		"function_tasks/a": clock, "function_tasks/b": clock, "function_cron/a": clock, "function_cron/b": clock,
		"backup/a": time.Date(2026, 12, 3, 10, 30, 0, 0, time.UTC),
		"backup/c": time.Date(2026, 12, 4, 3, 0, 0, 0, time.UTC),
	}
	if len(store.seeded) != len(want) {
		t.Fatalf("seeded %v, want %v", store.seeded, want)
	}
	for key, due := range want {
		if got, ok := store.seeded[key]; !ok || !got.Equal(due) {
			t.Errorf("%s seeded at %v, want %v", key, got, due)
		}
	}
}

func TestBackfillSkipsAScheduleItCannotParseAndKeepsGoing(t *testing.T) {
	store := &seedStore{seeded: map[string]time.Time{}}
	src := backfillSources(nil, []domain.BackupSchedule{
		{ProjectID: "bad", Cron: "nonsense", Enabled: true},
		{ProjectID: "ok", Cron: "30 * * * *", Enabled: true},
	})
	if err := Backfill(context.Background(), store, src, clock, log.New(io.Discard, "", 0)); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.seeded["backup/ok"]; !ok || len(store.seeded) != 1 {
		t.Fatalf("seeded %v, want only backup/ok", store.seeded)
	}
}

func TestBackfillReportsASourceItCannotRead(t *testing.T) {
	store := &seedStore{seeded: map[string]time.Time{}}
	src := Sources{
		FunctionProjects: func(context.Context) ([]string, error) { return nil, errors.New("db down") },
		Schedules:        func(context.Context) ([]domain.BackupSchedule, error) { return nil, nil },
	}
	if err := Backfill(context.Background(), store, src, clock, log.New(io.Discard, "", 0)); err == nil {
		t.Fatal("a failed read was hidden, so the dispatcher would start with rows missing")
	}
}
