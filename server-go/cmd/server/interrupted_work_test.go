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
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

type countedDeletions struct{ n int }

func (c *countedDeletions) FinishInterruptedDeletion(context.Context, *domain.DatabaseInstance) error {
	c.n++
	return nil
}

// The server starts the pass, and the pass looks by itself.
func TestTheServerStartsTheInterruptedWork(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil || !strings.Contains(string(src), "startInterruptedWork(store, provSvc, pauseSvc, deps.adminHandler.FinishOrgDeletes)") {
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
		stop := startInterruptedWork(store, d, nil, nil)
		time.Sleep(time.Minute)
		synctest.Wait()
		stop()
		if d.n == 0 {
			t.Fatal("nobody looked")
		}
	})
}

// A resume's room counts only when every server takes the same lock.
func TestTheServerSharesTheRoomLock(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil || !strings.Contains(string(src), "pauseSvc.SetPodSlots(k8sClient, roomLockOf(sqlStore))") {
		t.Fatal("runServer lost the shared lock", err)
	}
	if roomLockOf(&postgres.Store{}) == nil || roomLockOf(nil) != nil {
		t.Error("the shared lock is the platform database's, a single host has none")
	}
}

// An organisation's delete outlives its server only when the orders are wired.
func TestTheServerKeepsTheOrgDeleteOrders(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil || !strings.Contains(string(src), "wireOrgRevoke(adminHandler, ") {
		t.Fatal("runServer lost the orders", err)
	}
	wiring, err := os.ReadFile("interrupted_work.go")
	if err != nil || !strings.Contains(string(wiring), "adminHandler.SetOrgDeleteOrders(") {
		t.Fatal("the revoke lost the orders", err)
	}
}
