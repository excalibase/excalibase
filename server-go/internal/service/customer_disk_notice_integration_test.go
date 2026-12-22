//go:build integration

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// EXC-1067 item 2 on a real platform database: two leaders over one table mail each person once, and a
// send that fails gives its claim back so the mail still goes out.
func TestFlush_TwoLeadersMailOnceOnPostgres(t *testing.T) {
	pg := pgstore.New(t)
	lab := newDiskLab(t, "owner@example.test", "admin@example.test")
	first := lab.newNoticesOver(postgres.NewCustomerDiskMailLog(pg))
	second := lab.newNoticesOver(postgres.NewCustomerDiskMailLog(pg))
	first.Disk(context.Background(), lab.inst, 85)
	lab.sender.entered = make(chan struct{}, 4)
	lab.sender.block = make(chan struct{})

	firstDone, secondDone := make(chan struct{}), make(chan struct{})
	go func() { first.Flush(context.Background()); close(firstDone) }()
	<-lab.sender.entered
	go func() { second.Flush(context.Background()); close(secondDone) }()
	select {
	case <-secondDone:
	case <-time.After(500 * time.Millisecond):
	}
	close(lab.sender.block)
	<-firstDone
	<-secondDone
	if got := len(lab.sender.sent); got != 2 {
		t.Fatalf("%d mails from two leaders to two people, want 2", got)
	}
}

func TestFlush_AFailedSendIsRetriedByTheOtherLeaderOnPostgres(t *testing.T) {
	pg := pgstore.New(t)
	lab := newDiskLab(t, "owner@example.test")
	first := lab.newNoticesOver(postgres.NewCustomerDiskMailLog(pg))
	second := lab.newNoticesOver(postgres.NewCustomerDiskMailLog(pg))
	first.Disk(context.Background(), lab.inst, 85)
	lab.sender.fail = errors.New("provider down")
	first.Flush(context.Background())
	lab.sender.fail = nil
	lab.clock = lab.clock.Add(time.Minute)
	second.Flush(context.Background())
	if got := len(lab.sender.sent); got != 1 {
		t.Fatalf("%d mails after the failed send was taken over, want 1", got)
	}
	lab.clock = lab.clock.Add(time.Hour)
	first.Flush(context.Background())
	second.Flush(context.Background())
	if got := len(lab.sender.sent); got != 1 {
		t.Fatalf("%d mails after both led again, want still 1", got)
	}
}
