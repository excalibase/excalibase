package adminconsole

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

// recentChanges is what the persisted suspension rows say changed since a time.
type recentChanges struct {
	users []string
	err   error
	since time.Time
}

func (r *recentChanges) RecentSuspensionChanges(_ context.Context, since time.Time) ([]string, error) {
	r.since = since
	return r.users, r.err
}

func TestCatchUpAnnouncesEveryProjectOfARecentlyChangedAccount(t *testing.T) {
	svc, _, _, _ := newSuspensionFixture()
	announcer := &recordingAnnouncer{}
	svc.SetAnnouncer(announcer)
	svc.now = func() time.Time { return time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC) }
	history := &recentChanges{users: []string{"victim"}}
	svc.SetHistory(history)

	if err := svc.AnnounceRecent(context.Background(), time.Hour); err != nil {
		t.Fatalf("AnnounceRecent: %v", err)
	}
	if want := []string{"p1", "p2"}; !reflect.DeepEqual(announcer.projects, want) {
		t.Fatalf("announced %v, want %v", announcer.projects, want)
	}
	if want := time.Date(2026, 11, 29, 11, 0, 0, 0, time.UTC); !history.since.Equal(want) {
		t.Fatalf("looked back to %v, want %v", history.since, want)
	}
}

func TestCatchUpReportsAnAnnouncementThatFailedAndKeepsGoing(t *testing.T) {
	svc, _, _, _ := newSuspensionFixture()
	announcer := &recordingAnnouncer{fail: map[string]error{"p1": errors.New("bus down")}}
	svc.SetAnnouncer(announcer)
	svc.SetHistory(&recentChanges{users: []string{"victim"}})

	if err := svc.AnnounceRecent(context.Background(), time.Hour); err == nil {
		t.Fatal("a failed announcement must be returned")
	}
	if len(announcer.projects) != 2 {
		t.Fatalf("the other project must still be announced: %v", announcer.projects)
	}
}

func TestCatchUpReturnsAHistoryReadFailure(t *testing.T) {
	svc, _, _, _ := newSuspensionFixture()
	svc.SetAnnouncer(&recordingAnnouncer{})
	svc.SetHistory(&recentChanges{err: errors.New("db down")})

	if err := svc.AnnounceRecent(context.Background(), time.Hour); err == nil {
		t.Fatal("a history that cannot be read must be an error, not silence")
	}
}

func TestCatchUpWithoutAnAnnouncerOrHistoryDoesNothing(t *testing.T) {
	svc, _, _, _ := newSuspensionFixture()
	if err := svc.AnnounceRecent(context.Background(), time.Hour); err != nil {
		t.Fatalf("nothing wired: %v", err)
	}
}
