package adminconsole

import (
	"context"
	"errors"
	"testing"
	"time"
)

type fakeStuckSource struct {
	items []StuckAccountBrief
	err   error
}

func (f fakeStuckSource) StuckAccountDeletions(context.Context) ([]StuckAccountBrief, error) {
	return f.items, f.err
}

func stuckBriefs(n int) []StuckAccountBrief {
	base := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	out := make([]StuckAccountBrief, n)
	for i := range out {
		out[i] = StuckAccountBrief{UserID: "u-" + string(rune('a'+i)), DueAt: base.Add(time.Duration(i) * time.Hour)}
	}
	return out
}

func TestStuckAccounts_PagesInOrderAndCountsAll(t *testing.T) {
	attention := NewAttention(&fakeAttention{}).WithStuckAccounts(fakeStuckSource{items: stuckBriefs(5)})
	first, err := attention.StuckAccounts(context.Background(), "", 2)
	if err != nil || first.Total != 5 || len(first.Items) != 2 || first.Items[0].UserID != "u-a" || first.NextCursor == "" {
		t.Fatalf("first page %+v err %v", first, err)
	}
	second, err := attention.StuckAccounts(context.Background(), first.NextCursor, 2)
	if err != nil || len(second.Items) != 2 || second.Items[0].UserID != "u-c" || second.Total != 5 {
		t.Fatalf("second page %+v err %v", second, err)
	}
	last, err := attention.StuckAccounts(context.Background(), second.NextCursor, 2)
	if err != nil || len(last.Items) != 1 || last.Items[0].UserID != "u-e" || last.NextCursor != "" {
		t.Fatalf("last page %+v err %v, want one row and no next cursor", last, err)
	}
}

func TestStuckAccounts_AnAccountThatFinishedBetweenPagesDoesNotShiftThePage(t *testing.T) {
	items := stuckBriefs(4)
	first, _ := NewAttention(&fakeAttention{}).WithStuckAccounts(fakeStuckSource{items: items}).StuckAccounts(context.Background(), "", 2)
	rest := []StuckAccountBrief{items[1], items[2], items[3]}
	second, err := NewAttention(&fakeAttention{}).WithStuckAccounts(fakeStuckSource{items: rest}).StuckAccounts(context.Background(), first.NextCursor, 2)
	if err != nil || len(second.Items) != 2 || second.Items[0].UserID != "u-c" {
		t.Fatalf("second page %+v err %v: the first row finishing must not move the next page", second, err)
	}
}

func TestStuckAccounts_EmptyIsAnEmptyListNotNull(t *testing.T) {
	page, err := NewAttention(&fakeAttention{}).WithStuckAccounts(fakeStuckSource{}).StuckAccounts(context.Background(), "", 20)
	if err != nil || page.Items == nil || len(page.Items) != 0 || page.Total != 0 {
		t.Fatalf("page %+v err %v", page, err)
	}
}

func TestStuckAccounts_ABadCursorAndAFailedReadAreErrors(t *testing.T) {
	attention := NewAttention(&fakeAttention{}).WithStuckAccounts(fakeStuckSource{items: stuckBriefs(2)})
	if _, err := attention.StuckAccounts(context.Background(), "garbage!", 5); !errors.Is(err, ErrInvalidQuery) {
		t.Fatalf("err %v, want ErrInvalidQuery", err)
	}
	boom := errors.New("boom")
	if _, err := NewAttention(&fakeAttention{}).WithStuckAccounts(fakeStuckSource{err: boom}).StuckAccounts(context.Background(), "", 5); !errors.Is(err, boom) {
		t.Fatalf("err %v, want the read's error wrapped", err)
	}
}

func TestStuckAccounts_WithoutASourceTheListIsOff(t *testing.T) {
	attention := NewAttention(&fakeAttention{})
	if attention.HasStuckAccounts() {
		t.Fatal("a list with no source says it is on")
	}
	if !attention.WithStuckAccounts(fakeStuckSource{}).HasStuckAccounts() {
		t.Fatal("a list with a source says it is off")
	}
}

func TestStuckAccounts_RowsDueTogetherPageByUserID(t *testing.T) {
	due := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	items := []StuckAccountBrief{{UserID: "u-a", DueAt: due}, {UserID: "u-b", DueAt: due}, {UserID: "u-c", DueAt: due}}
	attention := NewAttention(&fakeAttention{}).WithStuckAccounts(fakeStuckSource{items: items})
	first, err := attention.StuckAccounts(context.Background(), "", 1)
	if err != nil || len(first.Items) != 1 || first.Items[0].UserID != "u-a" {
		t.Fatalf("first %+v err %v", first, err)
	}
	second, err := attention.StuckAccounts(context.Background(), first.NextCursor, 1)
	if err != nil || len(second.Items) != 1 || second.Items[0].UserID != "u-b" {
		t.Fatalf("second %+v err %v: a row due at the cursor's time pages by id, neither repeated nor skipped", second, err)
	}
}
