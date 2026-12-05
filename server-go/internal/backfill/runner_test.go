package backfill

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"
)

var errLock = errors.New("lock timeout")

// fakeTarget is a table of keys 1..max with a batch of size.
type fakeTarget struct {
	max, size   int
	applied     [][2]int // (last, bound] ranges applied, in order
	lockFails   int      // Apply fails with errLock this many times first
	applyErr    error
	afterApply  func(call int)
	calls       int
	empty       bool
	boundCalled int
}

func (f *fakeTarget) KeyRange(context.Context) (string, string, bool, error) {
	if f.empty {
		return "", "", false, nil
	}
	return "1", strconv.Itoa(f.max), true, nil
}

func (f *fakeTarget) NextBound(_ context.Context, last string, hasLast bool, end string) (string, bool, error) {
	f.boundCalled++
	from := 0
	if hasLast {
		from, _ = strconv.Atoi(last)
	}
	if limit, _ := strconv.Atoi(end); from+f.size > limit {
		return "", false, nil
	}
	return strconv.Itoa(from + f.size), true, nil
}

func (f *fakeTarget) Apply(_ context.Context, last string, hasLast bool, bound string) (int64, error) {
	f.calls++
	if f.lockFails > 0 {
		f.lockFails--
		return 0, errLock
	}
	if f.applyErr != nil {
		return 0, f.applyErr
	}
	from := 0
	if hasLast {
		from, _ = strconv.Atoi(last)
	}
	to, _ := strconv.Atoi(bound)
	f.applied = append(f.applied, [2]int{from, to})
	if f.afterApply != nil {
		f.afterApply(len(f.applied))
	}
	return int64(to - from), nil
}

func (f *fakeTarget) IsLockTimeout(err error) bool { return errors.Is(err, errLock) }

type memStore struct {
	saved   []Progress
	stopAt  int // StopRequested answers true from this call on (0 = never)
	checked int
}

func (m *memStore) Save(_ context.Context, p Progress) error {
	m.saved = append(m.saved, p)
	return nil
}
func (m *memStore) StopRequested(context.Context) (bool, error) {
	m.checked++
	return m.stopAt > 0 && m.checked >= m.stopAt, nil
}
func (m *memStore) last() Progress { return m.saved[len(m.saved)-1] }

func noSleep(context.Context, time.Duration) bool { return true }

func TestRunWalksTheWholeRangeInBatches(t *testing.T) {
	target, store := &fakeTarget{max: 25, size: 10}, &memStore{}
	got, err := Run(context.Background(), target, store, Progress{}, Options{Sleep: noSleep})
	if err != nil {
		t.Fatal(err)
	}
	want := [][2]int{{0, 10}, {10, 20}, {20, 25}}
	if len(target.applied) != 3 || target.applied[0] != want[0] || target.applied[1] != want[1] || target.applied[2] != want[2] {
		t.Fatalf("ranges %v want %v", target.applied, want)
	}
	if got.Status != StatusDone || got.Rows != 25 || got.Batches != 3 || store.last().Status != StatusDone {
		t.Fatalf("got %+v", got)
	}
}

func TestRunDoesNotChaseRowsInsertedAfterItStarted(t *testing.T) {
	target := &fakeTarget{max: 20, size: 10}
	target.afterApply = func(int) { target.max = 1000 }
	got, err := Run(context.Background(), target, &memStore{}, Progress{}, Options{Sleep: noSleep})
	if err != nil || got.Rows != 20 {
		t.Fatalf("got %+v %v", got, err)
	}
}

func TestRunEmptyTableIsDone(t *testing.T) {
	target := &fakeTarget{empty: true}
	got, err := Run(context.Background(), target, &memStore{}, Progress{}, Options{Sleep: noSleep})
	if err != nil || got.Status != StatusDone || target.calls != 0 {
		t.Fatalf("got %+v %v calls %d", got, err, target.calls)
	}
}

func TestRunResumesFromTheLastCommittedBatch(t *testing.T) {
	target := &fakeTarget{max: 30, size: 10}
	resumed := Progress{Status: StatusStopped, First: "1", End: "30", Last: "10", HasLast: true, Rows: 10, Batches: 1}
	got, err := Run(context.Background(), target, &memStore{}, resumed, Options{Sleep: noSleep})
	if err != nil {
		t.Fatal(err)
	}
	if len(target.applied) != 2 || target.applied[0] != [2]int{10, 20} {
		t.Fatalf("a resumed run starts after its checkpoint: %v", target.applied)
	}
	if got.Rows != 30 || got.Batches != 3 {
		t.Fatalf("got %+v", got)
	}
}

func TestRunStopsOnRequestAndKeepsItsPlace(t *testing.T) {
	target, store := &fakeTarget{max: 100, size: 10}, &memStore{stopAt: 3}
	got, err := Run(context.Background(), target, store, Progress{}, Options{Sleep: noSleep})
	if !errors.Is(err, ErrStopped) {
		t.Fatalf("err %v", err)
	}
	if got.Status != StatusStopped || got.Last != "20" || got.Rows != 20 {
		t.Fatalf("got %+v", got)
	}
	resumed, err := Run(context.Background(), target, &memStore{}, got, Options{Sleep: noSleep})
	if err != nil || resumed.Rows != 100 {
		t.Fatalf("resumed %+v %v", resumed, err)
	}
}

func TestRunWaitsOutALockAndRetriesTheSameBatch(t *testing.T) {
	target, store := &fakeTarget{max: 10, size: 10, lockFails: 3}, &memStore{}
	var waits []time.Duration
	sleeper := func(_ context.Context, d time.Duration) bool { waits = append(waits, d); return true }
	got, err := Run(context.Background(), target, store, Progress{}, Options{LockBackoff: time.Second, MaxBackoff: 3 * time.Second, Sleep: sleeper})
	if err != nil || got.Status != StatusDone || got.Rows != 10 {
		t.Fatalf("got %+v %v", got, err)
	}
	if len(waits) != 3 || waits[0] != time.Second || waits[1] != 2*time.Second || waits[2] != 3*time.Second {
		t.Fatalf("waits %v want 1s,2s,3s (capped)", waits)
	}
	seenWaiting := false
	for _, p := range store.saved {
		seenWaiting = seenWaiting || p.Status == StatusWaiting
	}
	if !seenWaiting {
		t.Fatal("progress never said it was waiting for a lock")
	}
}

func TestRunFailsOnAnyOtherError(t *testing.T) {
	boom := errors.New(`column "x" does not exist`)
	target, store := &fakeTarget{max: 10, size: 10, applyErr: boom}, &memStore{}
	got, err := Run(context.Background(), target, store, Progress{}, Options{Sleep: noSleep})
	if !errors.Is(err, boom) || got.Status != StatusFailed || store.last().Message != boom.Error() {
		t.Fatalf("got %+v %v", got, err)
	}
}

func TestRunCancelledContextSavesStoppedState(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	target, store := &fakeTarget{max: 100, size: 10}, &memStore{}
	target.afterApply = func(n int) {
		if n == 2 {
			cancel()
		}
	}
	got, err := Run(ctx, target, store, Progress{}, Options{Sleep: noSleep})
	if err == nil || got.Status != StatusStopped || store.last().Status != StatusStopped || got.Last != "20" {
		t.Fatalf("got %+v %v", got, err)
	}
}

func TestFraction(t *testing.T) {
	cases := []struct {
		p    Progress
		want float64
	}{
		{Progress{First: "1", End: "100"}, 0},
		{Progress{First: "1", End: "100", Last: "50", HasLast: true}, 0.5},
		{Progress{First: "1", End: "100", Last: "100", HasLast: true}, 1},
		{Progress{First: "a", End: "b"}, -1},
	}
	for _, tc := range cases {
		if got := tc.p.Fraction(); got != tc.want {
			t.Errorf("%+v: got %v want %v", tc.p, got, tc.want)
		}
	}
}

func TestRunCancelledInsideABatchIsStoppedNotFailed(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	target, store := &fakeTarget{max: 100, size: 10}, &memStore{}
	target.applyErr = context.Canceled
	cancel()
	got, err := Run(ctx, target, store, Progress{First: "1", End: "100"}, Options{Sleep: noSleep})
	if err == nil || got.Status != StatusStopped {
		t.Fatalf("got %+v %v", got, err)
	}
}
