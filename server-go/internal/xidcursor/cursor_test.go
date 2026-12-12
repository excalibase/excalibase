package xidcursor

import (
	"context"
	"errors"
	"testing"
)

// fakeSource answers changes from watermark with rows, and a snapshot with
// snapRows; it records which read was made and from where.
type fakeSource struct {
	watermark uint64
	rows      []int
	snapRows  []int
	err       error
	from      string
	limit     int
	changes   int
	snapshots int
}

func (f *fakeSource) readChanges(_ context.Context, from string, limit int) (uint64, []int, error) {
	f.changes++
	f.from, f.limit = from, limit
	return f.watermark, f.rows, f.err
}

func (f *fakeSource) readSnapshot(context.Context) (uint64, []int, error) {
	f.snapshots++
	return f.watermark, f.snapRows, f.err
}

func pull(f *fakeSource, after string, page int) (Page[int], error) {
	return Pull(context.Background(), after, page, f.readChanges, f.readSnapshot)
}

func TestPullServesChangesFromAGoodCursor(t *testing.T) {
	f := &fakeSource{watermark: 900, rows: []int{1, 2}}
	got, err := pull(f, "800", 10)
	if err != nil || got.Snapshot || got.Cursor != "900" || len(got.Rows) != 2 {
		t.Fatalf("page = %+v, %v", got, err)
	}
	if f.from != "800" || f.limit != 11 || f.snapshots != 0 {
		t.Fatalf("read from %q limit %d, snapshots %d; want one row past the page to see an overflow", f.from, f.limit, f.snapshots)
	}
}

func TestPullFallsBackToASnapshot(t *testing.T) {
	cases := map[string]struct {
		after string
		rows  []int
	}{
		"empty cursor":     {"", nil},
		"not a number":     {"abc", nil},
		"zero":             {"0", nil},
		"negative":         {"-5", nil},
		"ahead of the db":  {"901", nil},
		"more than a page": {"800", []int{1, 2, 3}},
	}
	for name, tc := range cases {
		f := &fakeSource{watermark: 900, rows: tc.rows, snapRows: []int{7}}
		got, err := pull(f, tc.after, 2)
		if err != nil || !got.Snapshot || got.Cursor != "900" || len(got.Rows) != 1 || got.Rows[0] != 7 {
			t.Errorf("%s: page = %+v, %v", name, got, err)
		}
	}
}

func TestPullReturnsTheReadError(t *testing.T) {
	down := errors.New("db down")
	for _, after := range []string{"", "800"} {
		f := &fakeSource{err: down}
		if _, err := pull(f, after, 2); !errors.Is(err, down) {
			t.Errorf("after %q: error %v", after, err)
		}
	}
}

func TestPullNeverReturnsNilRows(t *testing.T) {
	f := &fakeSource{watermark: 5}
	got, err := pull(f, "", 2)
	if err != nil || got.Rows == nil {
		t.Fatalf("an empty snapshot must be an empty list, not null: %+v, %v", got, err)
	}
}
