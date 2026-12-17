package trust

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

var testCutoff = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

type fakeMarkers struct {
	run   *BackfillRun
	err   error
	reads int
}

func (f *fakeMarkers) LatestBackfill(context.Context) (*BackfillRun, error) {
	f.reads++
	return f.run, f.err
}

func TestFlagOnWithoutABackfillRefusesToStart(t *testing.T) {
	err := RequireBackfill(context.Background(), on(), &fakeMarkers{}, testCutoff)
	if !errors.Is(err, ErrBackfillMissing) {
		t.Fatalf("got %v, want ErrBackfillMissing", err)
	}
	for _, word := range []string{"FEATURE_LIMITEDTRIAL", "backfill"} {
		if !strings.Contains(err.Error(), word) {
			t.Errorf("the error does not explain itself (missing %q): %v", word, err)
		}
	}
}

func TestFlagOnWithABackfillStarts(t *testing.T) {
	run := &BackfillRun{FinishedAt: time.Now(), Cutoff: testCutoff}
	if err := RequireBackfill(context.Background(), on(), &fakeMarkers{run: run}, testCutoff); err != nil {
		t.Errorf("refused although the backfill ran: %v", err)
	}
}

func TestFlagOffNeverLooksForABackfill(t *testing.T) {
	markers := &fakeMarkers{err: errors.New("must not be read")}
	if err := RequireBackfill(context.Background(), off(), markers, testCutoff); err != nil || markers.reads != 0 {
		t.Errorf("flag off: %v, reads=%d", err, markers.reads)
	}
}

func TestFlagOnFailsClosedWhenTheMarkerCannotBeRead(t *testing.T) {
	cause := errors.New("db down")
	if err := RequireBackfill(context.Background(), on(), &fakeMarkers{err: cause}, testCutoff); !errors.Is(err, cause) {
		t.Errorf("read error: %v", err)
	}
	if err := RequireBackfill(context.Background(), on(), nil, testCutoff); !errors.Is(err, ErrBackfillMissing) {
		t.Errorf("no marker source: %v", err)
	}
}

// A backfill that used another cutoff granted full to a different set of accounts than the one configured now.
func TestAMarkerWithAnotherCutoffRefusesToStart(t *testing.T) {
	run := &BackfillRun{FinishedAt: time.Now(), Cutoff: testCutoff.AddDate(0, 0, -7).In(time.FixedZone("pst", -8*3600))}
	err := RequireBackfill(context.Background(), on(), &fakeMarkers{run: run}, testCutoff)
	if !errors.Is(err, ErrBackfillCutoffMismatch) {
		t.Fatalf("got %v, want ErrBackfillCutoffMismatch", err)
	}
	for _, word := range []string{"TRUST_GRANDFATHER_BEFORE", "2026-10-25", "2026-11-01"} {
		if !strings.Contains(err.Error(), word) {
			t.Errorf("the error does not name %q: %v", word, err)
		}
	}
}

func TestACutoffInAnotherZoneButTheSameInstantIsTheSame(t *testing.T) {
	zone := time.FixedZone("ict", 7*3600)
	run := &BackfillRun{FinishedAt: time.Now(), Cutoff: testCutoff.In(zone)}
	if err := RequireBackfill(context.Background(), on(), &fakeMarkers{run: run}, testCutoff); err != nil {
		t.Errorf("same instant refused: %v", err)
	}
}

// emptyAwareMarkers is a store that can also say whether it holds any account.
type emptyAwareMarkers struct {
	fakeMarkers
	accounts int
	recorded []BackfillRun
	failWith error
}

func (e *emptyAwareMarkers) RecordBackfillIfNoAccounts(_ context.Context, run BackfillRun) (bool, error) {
	if e.failWith != nil {
		return false, e.failWith
	}
	if e.accounts > 0 {
		return false, nil
	}
	e.recorded = append(e.recorded, run)
	e.run = &run
	return true, nil
}

// A fresh install has nothing to grandfather, so boot records the marker itself.
func TestFlagOnOnAFreshPlatformRecordsTheMarkerAndStarts(t *testing.T) {
	store := &emptyAwareMarkers{}
	if err := RequireBackfill(context.Background(), on(), store, testCutoff); err != nil {
		t.Fatalf("a fresh platform refused to start: %v", err)
	}
	if len(store.recorded) != 1 || !store.recorded[0].Cutoff.Equal(testCutoff) || store.recorded[0].FinishedAt.IsZero() {
		t.Errorf("marker recorded %+v, want one with the configured cutoff and a finish time", store.recorded)
	}
}

// Control: the same store with accounts in it still refuses, and records nothing.
func TestFlagOnOnAPlatformWithAccountsStillRefuses(t *testing.T) {
	store := &emptyAwareMarkers{accounts: 3}
	err := RequireBackfill(context.Background(), on(), store, testCutoff)
	if !errors.Is(err, ErrBackfillMissing) {
		t.Fatalf("got %v, want ErrBackfillMissing", err)
	}
	if len(store.recorded) != 0 {
		t.Errorf("a marker was recorded over existing accounts: %+v", store.recorded)
	}
}

func TestFlagOffNeverRecordsAMarker(t *testing.T) {
	store := &emptyAwareMarkers{}
	if err := RequireBackfill(context.Background(), off(), store, testCutoff); err != nil || len(store.recorded) != 0 {
		t.Errorf("flag off: %v, recorded %+v", err, store.recorded)
	}
}

// An existing marker is left alone; the empty-store path is not tried.
func TestAnExistingMarkerIsNotRewritten(t *testing.T) {
	store := &emptyAwareMarkers{}
	store.run = &BackfillRun{FinishedAt: time.Now(), Cutoff: testCutoff}
	if err := RequireBackfill(context.Background(), on(), store, testCutoff); err != nil || len(store.recorded) != 0 {
		t.Errorf("existing marker: %v, recorded %+v", err, store.recorded)
	}
}

// Could not tell whether the store is empty: fail closed.
func TestAFailedEmptyCheckRefusesToStart(t *testing.T) {
	cause := errors.New("db down")
	store := &emptyAwareMarkers{failWith: cause}
	if err := RequireBackfill(context.Background(), on(), store, testCutoff); !errors.Is(err, cause) {
		t.Errorf("got %v, want the cause", err)
	}
}
