package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type countedDeletions struct{ n int }

func (c *countedDeletions) FinishInterruptedDeletion(context.Context, *domain.DatabaseInstance) error {
	c.n++
	return nil
}

// The server starts the pass, and the pass looks by itself.
func TestTheServerStartsTheInterruptedWork(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil || !strings.Contains(string(src), "startInterruptedWork(store, provSvc, pauseSvc)") {
		t.Fatal("runServer does not start it", err)
	}
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Create(&domain.DatabaseInstance{ProjectID: "p", OrgID: "o", Status: string(domain.StatusDeleting),
		UpdatedAt: &domain.FlexTime{Time: time.Unix(0, 0)}}); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		d := &countedDeletions{}
		stop := startInterruptedWork(store, d, nil)
		time.Sleep(time.Minute)
		synctest.Wait()
		stop()
		if d.n == 0 {
			t.Fatal("nobody looked")
		}
	})
}
