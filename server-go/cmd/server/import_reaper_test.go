package main

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/importrun"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/locktest"
)

type leadingStore struct {
	storage.PlatformStore
	locks *locktest.Source
}

func (s leadingStore) LeaderLock(key int64) storage.LeaderLock { return s.locks.Lock(key) }

type presentProjects struct{ importrun.Probe }

func (presentProjects) Exists(string) (bool, error) { return true, nil }

func TestTheStartedImportReaperSettlesAnAbandonedRun(t *testing.T) {
	runs := importrun.NewMemoryStore()
	if err := runs.Insert(context.Background(), importrun.Run{ID: "imp-1", ProjectID: "p", Status: importrun.Running}); err != nil {
		t.Fatal(err)
	}
	imports := handler.NewTableImportHandler(nil, nil, nil, nil)
	imports.SetRuns(runs, presentProjects{})
	defer startImportReaper(leadingStore{locks: locktest.NewSource()}, imports)()
	deadline := time.Now().Add(5 * time.Second)
	for {
		run, err := runs.Get(context.Background(), "p", "imp-1")
		if err != nil {
			t.Fatal(err)
		}
		if run.Status == importrun.Failed {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("still %s", run.Status)
		}
		<-time.After(10 * time.Millisecond)
	}
}
