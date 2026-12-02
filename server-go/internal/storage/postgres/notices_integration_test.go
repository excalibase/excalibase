//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/banner"
)

func storedNotice(id string, starts, ends time.Time) banner.Notice {
	return banner.Notice{ID: id, Text: "text " + id, Level: banner.LevelWarning, Link: "https://status.test/" + id,
		StartsAt: starts, EndsAt: ends, CreatedBy: "admin-1", CreatedAt: starts}
}

// EXC-950: a notice is read by the window it runs in, a new one ends the open one, and an ended one is gone.
func TestStudioNoticesFollowTheirWindow(t *testing.T) {
	ctx := context.Background()
	store := NewNotices(testStore(t).db)
	now := time.Now().UTC().Truncate(time.Microsecond)

	if _, err := store.Publish(ctx, storedNotice("n-past", now.Add(-3*time.Hour), now.Add(-2*time.Hour)), now); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Active(ctx, now); err != nil || got != nil {
		t.Fatalf("a past notice is not active: %+v %v", got, err)
	}
	if _, err := store.Publish(ctx, storedNotice("n-one", now.Add(-time.Minute), now.Add(time.Hour)), now); err != nil {
		t.Fatal(err)
	}
	got, err := store.Active(ctx, now)
	if err != nil || got == nil || got.ID != "n-one" || got.Link != "https://status.test/n-one" || got.Level != banner.LevelWarning {
		t.Fatalf("active = %+v %v", got, err)
	}
	if _, err := store.Publish(ctx, storedNotice("n-two", now, now.Add(time.Hour)), now); err != nil {
		t.Fatal(err)
	}
	got, _ = store.Active(ctx, now.Add(time.Second))
	if got == nil || got.ID != "n-two" {
		t.Fatalf("the newer notice replaces the older, got %+v", got)
	}
	if got, _ := store.Active(ctx, now.Add(2*time.Hour)); got != nil {
		t.Fatal("a notice is not active past its end")
	}
	assertEndedNoticeIsGone(t, store, now)
	list, err := store.Recent(ctx, 10)
	if err != nil || len(list) != 3 {
		t.Fatalf("recent = %d %v", len(list), err)
	}
}

func TestStudioNoticesRefuseWhatTheTableForbids(t *testing.T) {
	ctx := context.Background()
	store := NewNotices(testStore(t).db)
	now := time.Now().UTC()
	insecure := storedNotice("n-http", now, now.Add(time.Hour))
	insecure.Link = "http://status.test"
	if _, err := store.Publish(ctx, insecure, now); err == nil {
		t.Fatal("the table must refuse an http link")
	}
	reversed := storedNotice("n-rev", now, now.Add(-time.Hour))
	if _, err := store.Publish(ctx, reversed, now); err == nil {
		t.Fatal("the table must refuse an end before the start")
	}
	noLink := storedNotice("n-nolink", now, now.Add(time.Hour))
	noLink.Link = ""
	if _, err := store.Publish(ctx, noLink, now); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.Active(ctx, now.Add(time.Second)); got == nil || got.Link != "" {
		t.Fatalf("no link stays empty: %+v", got)
	}
}

func assertEndedNoticeIsGone(t *testing.T, store *Notices, now time.Time) {
	t.Helper()
	ctx := context.Background()
	if ended, err := store.End(ctx, "n-two", now.Add(time.Minute)); err != nil || !ended {
		t.Fatalf("end = %v %v", ended, err)
	}
	if again, _ := store.End(ctx, "n-two", now.Add(2*time.Minute)); again {
		t.Fatal("ending an ended notice finds nothing")
	}
	if got, _ := store.Active(ctx, now.Add(2*time.Minute)); got != nil {
		t.Fatalf("ended notice still active: %+v", got)
	}
}
