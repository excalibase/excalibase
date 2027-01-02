package duework

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A disk that hangs (here a pipe nobody writes to) ends each question with its own limit, and only one of them waits on the disk.
func TestANoteOnADiskThatHangsEndsInTime(t *testing.T) {
	note := &FileNote{Path: filepath.Join(t.TempDir(), "queue-note")}
	if err := syscall.Mkfifo(note.Path, 0o600); err != nil {
		t.Fatal(err)
	}
	for what, ask := range map[string]func(context.Context) error{
		"read":  func(ctx context.Context) error { _, err := note.Seen(ctx); return err },
		"try":   note.MayWrite,
		"write": func(ctx context.Context) error { return note.Raise(ctx, 7) },
		"again": func(ctx context.Context) error { _, err := note.Seen(ctx); return err },
	} {
		ended := make(chan error, 1)
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		go func() { ended <- ask(ctx) }()
		select {
		case err := <-ended:
			// The try writes beside the note and may be the first one: then nothing hangs.
			if what != "try" && !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%s: %v", what, err)
			}
		case <-time.After(10 * time.Second):
			t.Errorf("%s: still waits", what)
		}
		cancel()
	}
	// The disk answers again: the one that hung ends, and the note is read as before.
	disk, err := os.OpenFile(note.Path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := disk.WriteString("7"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	time.AfterFunc(50*time.Millisecond, func() { _ = disk.Close() })
	note.busy <- struct{}{}
	<-note.busy
	if err := errors.Join(os.Remove(note.Path), os.WriteFile(note.Path, []byte("8"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if number, err := note.Seen(ctx); err != nil || number != 8 {
		t.Errorf("after the disk is back: %d, %v", number, err)
	}
}
