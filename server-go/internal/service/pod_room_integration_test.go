//go:build integration

package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// twoWake resumes two paused projects at (nearly) the same time on two servers with room for one of them.
func twoWake(l *podRoomLab, id string, tier domain.TierType, free, pods int64, appear, later time.Duration) {
	t := l.t
	t.Helper()
	n := newRoomNodes(free, appear)
	n.db, n.give = pods, time.Second
	servers := []*PauseService{l.server(l.one, n, n), l.server(l.two, n, n)}
	ids := []string{id + "a", id + "b"}
	for _, project := range ids {
		l.add(project, "PAUSED", tier)
	}
	var errs [2]error
	var both sync.WaitGroup
	gate := make(chan struct{})
	for i := range ids {
		both.Go(func() {
			<-gate
			time.Sleep(time.Duration(i) * later)
			errs[i] = servers[i].Resume(context.Background(), ids[i])
		})
	}
	close(gate)
	both.Wait()
	refused := 0
	for i := range ids {
		switch {
		case errors.Is(errs[i], ErrNoPodSlots):
			refused++
			if got := projectState(l.one, ids[i]); got != "PAUSED" {
				t.Errorf("%s: the refused one reads %s", ids[i], got)
			}
		case errs[i] != nil || projectState(l.one, ids[i]) != "ACTIVE":
			t.Errorf("%s: %v, reads %s", ids[i], errs[i], projectState(l.one, ids[i]))
		}
	}
	if refused != 1 {
		t.Errorf("%s: %d refused, want 1: %v", id, refused, errs)
	}
	// The rows of one round must not keep a place in the next.
	if _, err := l.one.DB().Exec(`UPDATE database_instances SET status = 'PAUSED'`); err != nil {
		t.Fatal(err)
	}
}

func TestTwoServersOneRoom(t *testing.T) {
	l := newPodRoomLab(t)
	for round := range 10 {
		twoWake(l, fmt.Sprintf("once%d", round), domain.Free, 2, 1, 0, 0)
		twoWake(l, fmt.Sprintf("late%d", round), domain.Free, 2, 1, 300*time.Millisecond, 0)
		twoWake(l, fmt.Sprintf("three%d", round), domain.Standard, 4, 3, 300*time.Millisecond, 0)
	}
}

func TestTheSecondClickSeesAPlaceWhosePodsAreNotThereYet(t *testing.T) {
	l := newPodRoomLab(t)
	for i, later := range []time.Duration{0, 100 * time.Millisecond, 250 * time.Millisecond} {
		twoWake(l, fmt.Sprintf("later%d", i), domain.Free, 2, 1, 300*time.Millisecond, later)
	}
}

// fortyWake is 40 resumes at once on two servers; it answers how many started.
func fortyWake(l *podRoomLab, name string, free int64) int {
	n := newRoomNodes(free, 200*time.Millisecond)
	servers := []*PauseService{l.server(l.one, n, slowList{n, 50 * time.Millisecond}), l.server(l.two, n, slowList{n, 50 * time.Millisecond})}
	for i := range 40 {
		l.add(fmt.Sprintf("%s%d", name, i), "PAUSED", domain.Free)
	}
	var all sync.WaitGroup
	var mu sync.Mutex
	started := 0
	for i := range 40 {
		all.Go(func() {
			done := make(chan error, 1)
			ok, err := servers[i%2].StartResume(context.Background(), fmt.Sprintf("%s%d", name, i), func(err error) { done <- err })
			if ok && err == nil {
				err = <-done
			}
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				started++
			} else if !errors.Is(err, ErrNoPodSlots) {
				l.t.Errorf("%s%d: %v", name, i, err)
			}
		})
	}
	all.Wait()
	return started
}

func TestFortyResumesAtOnceTakeExactlyTheRoom(t *testing.T) {
	if got := fortyWake(newPodRoomLab(t), "forty", 20); got != 10 {
		t.Errorf("%d started, want 10", got)
	}
}

func TestRoomForAllRefusesNobody(t *testing.T) {
	l := newPodRoomLab(t)
	if got := fortyWake(l, "all", 80); got != 40 {
		t.Errorf("%d of 40 started", got)
	}
	// The same project on both servers at once: one start, nobody is told there is no room.
	l.add("same", "PAUSED", domain.Free)
	n := newRoomNodes(2, 100*time.Millisecond)
	a, b := l.server(l.one, n, n), l.server(l.two, n, n)
	var both sync.WaitGroup
	var errs [2]error
	both.Go(func() { errs[0] = a.Resume(context.Background(), "same") })
	both.Go(func() { errs[1] = b.Resume(context.Background(), "same") })
	both.Wait()
	if projectState(l.one, "same") != "ACTIVE" || n.placed["ns-same"] != 2 || errors.Is(errs[0], ErrNoPodSlots) || errors.Is(errs[1], ErrNoPodSlots) {
		t.Errorf("%v, reads %s, pods %d", errs, projectState(l.one, "same"), n.placed["ns-same"])
	}
}
