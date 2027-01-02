package duework

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestTheQueuesNoteInAFile(t *testing.T) {
	ctx, note := context.Background(), &FileNote{Path: filepath.Join(t.TempDir(), "queue-note")}
	if n, err := note.Seen(ctx); n != WitnessMissing || err != nil {
		t.Errorf("before the first start: %d, %v", n, err)
	}
	for _, step := range [][2]int64{{0, 0}, {7, 7}, {5, 7}, {9, 9}} {
		if err := note.Raise(ctx, step[0]); err != nil {
			t.Fatal(err)
		}
		if n, err := note.Seen(ctx); n != step[1] || err != nil {
			t.Errorf("after %d: %d, %v", step[0], n, err)
		}
	}
	gone := &FileNote{Path: filepath.Join(t.TempDir(), "no-such-folder", "queue-note")}
	if err := gone.Raise(ctx, 1); err == nil {
		t.Error("a note that cannot be written counts as written")
	}
}

func TestAFileThatHoldsNoNumberIsNeverMissing(t *testing.T) {
	ctx, note := context.Background(), &FileNote{Path: filepath.Join(t.TempDir(), "queue-note")}
	for _, bad := range []string{"", "many", "-4"} {
		if err := os.WriteFile(note.Path, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if n, err := note.Seen(ctx); err == nil {
			t.Errorf("%q reads as %d", bad, n)
		}
		if err := note.Raise(ctx, 5); err == nil {
			t.Errorf("%q is written over", bad)
		}
	}
}

// A disk that takes no byte more: the old number stays whole, nothing half written is left, and it goes on when there is room.
func TestTheQueuesNoteOnAFullDisk(t *testing.T) {
	ctx, note := context.Background(), &FileNote{Path: filepath.Join(t.TempDir(), "queue-note")}
	if err := note.Raise(ctx, 7); err != nil {
		t.Fatal(err)
	}
	var room syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &room); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 0, Max: room.Max}); err != nil {
		t.Fatal(err)
	}
	err := note.Raise(ctx, 9)
	if back := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &room); back != nil {
		t.Fatal(back)
	}
	if err == nil {
		t.Error("a note that found no room counts as written")
	}
	if n, err := note.Seen(ctx); n != 7 || err != nil {
		t.Errorf("after the full disk: %d, %v", n, err)
	}
	if left, _ := os.ReadDir(filepath.Dir(note.Path)); len(left) != 1 {
		t.Errorf("%d files are left", len(left))
	}
	if err := note.Raise(ctx, 9); err != nil {
		t.Error(err)
	}
}

// The try at the start leaves the note as it is and no file beside it; a folder that is not there is told.
func TestTheTryToWriteTheFileChangesNothing(t *testing.T) {
	ctx, note := context.Background(), &FileNote{Path: filepath.Join(t.TempDir(), "queue-note")}
	for _, want := range []int64{WitnessMissing, 7} {
		if want > 0 {
			if err := note.Raise(ctx, want); err != nil {
				t.Fatal(err)
			}
		}
		err := note.MayWrite(ctx)
		if seen, seenErr := note.Seen(ctx); err != nil || seenErr != nil || seen != want {
			t.Errorf("tried with %d: %v; seen %d, %v", want, err, seen, seenErr)
		}
	}
	if left, _ := os.ReadDir(filepath.Dir(note.Path)); len(left) != 1 {
		t.Errorf("%d files are left", len(left))
	}
	gone := &FileNote{Path: filepath.Join(t.TempDir(), "no-such-folder", "queue-note")}
	if err := gone.MayWrite(ctx); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("no folder: %v", err)
	}
}
