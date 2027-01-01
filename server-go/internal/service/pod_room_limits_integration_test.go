//go:build integration

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// resumed resumes id and says how long it took.
func resumed(l *podRoomLab, s *PauseService, id string) (time.Duration, error) {
	begin := time.Now()
	err := s.Resume(context.Background(), id)
	return time.Since(begin), err
}

func TestAHangingServerKeepsAResumeTenSeconds(t *testing.T) {
	l := newPodRoomLab(t)
	t.Run("the room is locked by a server that stands still", func(t *testing.T) {
		release, err := l.two.LockProject(context.Background(), roomLockKey)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		l.add("locked", "PAUSED", domain.Free)
		n := newRoomNodes(2, 0)
		took, err := resumed(l, l.server(l.one, n, n), "locked")
		if err != nil || took < 9*time.Second || took > 20*time.Second {
			t.Errorf("%v after %s", err, took)
		}
		l.add("full", "PAUSED", domain.Free)
		n = newRoomNodes(1, 0)
		if err := l.server(l.one, n, n).Resume(context.Background(), "full"); !errors.Is(err, ErrNoPodSlots) {
			t.Errorf("without the lock it must still count: %v", err)
		}
	})
	t.Run("the cluster does not answer", func(t *testing.T) {
		l.add("silent", "PAUSED", domain.Free)
		n := newRoomNodes(100, 0)
		took, err := resumed(l, l.server(l.one, n, slowList{n, time.Hour}), "silent")
		if err != nil || took < 4*time.Second || took > 9*time.Second {
			t.Errorf("%v after %s", err, took)
		}
	})
}

func TestADeadServersPlaceIsKeptAndFinished(t *testing.T) {
	l := newPodRoomLab(t)
	l.add("dead", "RESUMING", domain.Free) // what the dead server left: the order written, no pod
	l.add("next", "PAUSED", domain.Free)
	n := newRoomNodes(2, 0)
	s := l.server(l.two, n, n)
	if err := s.Resume(context.Background(), "next"); !errors.Is(err, ErrNoPodSlots) {
		t.Errorf("the dead server's place was given away: %v", err)
	}
	w := NewInterruptedWork(l.two, s, s, nil)
	w.now = func() time.Time { return time.Now().Add(interruptedLookEvery + interruptedQuiet) }
	w.RunOnce(context.Background())
	if got := projectState(l.one, "dead"); got != "ACTIVE" {
		t.Error("not finished:", got)
	}
}

func TestAStuckOrFailedResumeKeepsNobodyOut(t *testing.T) {
	l := newPodRoomLab(t)
	failed, old := l.add("failed", "RESUMING", domain.Free), l.add("stuck", "RESUMING", domain.Free)
	failed.FailureReason = "resume did not complete"
	old.UpdatedAt = &domain.FlexTime{Time: time.Now().Add(-resumeHoldsRoom - time.Minute)}
	if err := errors.Join(l.one.Update(failed), l.one.Update(old)); err != nil {
		t.Fatal(err)
	}
	l.add("next", "PAUSED", domain.Free)
	n := newRoomNodes(2, 0)
	if err := l.server(l.one, n, n).Resume(context.Background(), "next"); err != nil {
		t.Error("kept out:", err)
	}
}

// An older server counts the cluster alone, takes no lock and looks at no other row; its RESUMING row is counted.
func TestAnOlderServersResumeIsCounted(t *testing.T) {
	l := newPodRoomLab(t)
	n := newRoomNodes(2, 400*time.Millisecond)
	l.add("old", "PAUSED", domain.Free)
	l.add("new", "PAUSED", domain.Free)
	first := make(chan error, 1)
	go func() { first <- l.server(l.two, n, nil).Resume(context.Background(), "old") }()
	for end := time.Now().Add(5 * time.Second); projectState(l.one, "old") != "RESUMING"; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the older server did not begin")
		}
	}
	err := l.server(l.one, n, n).Resume(context.Background(), "new")
	if !errors.Is(err, ErrNoPodSlots) {
		t.Errorf("the place was given twice: %v", err)
	}
	if err := <-first; err != nil {
		t.Error(err)
	}
}

func TestARefusedResumeChangesNothing(t *testing.T) {
	l := newPodRoomLab(t)
	row := l.add("refused", "PAUSED", domain.Free)
	at := time.Now().Add(48 * time.Hour)
	row.DeletionScheduledAt = &at
	if err := l.one.Update(row); err != nil {
		t.Fatal(err)
	}
	n := newRoomNodes(1, 0)
	err := l.server(l.one, n, n).Resume(context.Background(), "refused")
	after, readErr := l.one.FindByProjectID("refused")
	if !errors.Is(err, ErrNoPodSlots) || readErr != nil || after.Status != "PAUSED" || after.DeletionScheduledAt == nil {
		t.Errorf("%v %v, reads %+v", err, readErr, after)
	}
}

// The write of RESUMING is refused as a full disk refuses it: the row stays, and the room is not left locked.
func TestAResumeThatCannotBeWrittenGivesTheRoomBack(t *testing.T) {
	l := newPodRoomLab(t)
	l.add("unwritten", "PAUSED", domain.Free)
	l.add("next", "PAUSED", domain.Free)
	for _, q := range []string{
		`CREATE FUNCTION full_disk() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'could not extend file' USING ERRCODE = '53100'; END $$`,
		`CREATE TRIGGER full_disk BEFORE UPDATE ON database_instances FOR EACH ROW WHEN (NEW.project_id = 'unwritten') EXECUTE FUNCTION full_disk()`,
	} {
		if _, err := l.one.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	n := newRoomNodes(2, 0)
	if err := l.server(l.one, n, n).Resume(context.Background(), "unwritten"); err == nil || projectState(l.one, "unwritten") != "PAUSED" {
		t.Errorf("%v, reads %s", err, projectState(l.one, "unwritten"))
	}
	took, err := resumed(l, l.server(l.two, n, n), "next")
	if err != nil || took > 5*time.Second {
		t.Errorf("%v after %s", err, took)
	}
}
