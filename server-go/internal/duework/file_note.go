package duework

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// FileNote is the note outside our database on a single host: one file, one server.
type FileNote struct {
	Path string
	mu   sync.Mutex
}

// Seen reads the number; a file that holds none is an error, never "missing".
func (f *FileNote) Seen(context.Context) (int64, error) {
	body, err := os.ReadFile(f.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return WitnessMissing, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read the queue's note: %w", err)
	}
	number, err := strconv.ParseInt(strings.TrimSpace(string(body)), 10, 64)
	if err != nil || number < 0 {
		return 0, fmt.Errorf("the queue's note does not hold a number: %q", body)
	}
	return number, nil
}

// MayWrite tries a file beside the note, which stays as it is.
func (f *FileNote) MayWrite(context.Context) error {
	try, err := os.CreateTemp(filepath.Dir(f.Path), ".queue-note-*")
	if err != nil {
		return fmt.Errorf("write beside the queue's note: %w", err)
	}
	_, err = try.WriteString("0")
	return errors.Join(err, try.Close(), os.Remove(try.Name()))
}

// Raise writes the number unless a higher one stands there: a new file first, then its name, so a full disk or a crash
// leaves the old one whole.
func (f *FileNote) Raise(ctx context.Context, number int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if seen, err := f.Seen(ctx); err != nil || seen >= number {
		return err
	}
	next, err := os.CreateTemp(filepath.Dir(f.Path), ".queue-note-*")
	if err != nil {
		return fmt.Errorf("write the queue's note: %w", err)
	}
	_, err = next.WriteString(strconv.FormatInt(number, 10))
	err = errors.Join(err, next.Sync(), next.Close())
	if err == nil {
		err = os.Rename(next.Name(), f.Path)
	}
	if err != nil {
		return errors.Join(fmt.Errorf("write the queue's note: %w", err), os.Remove(next.Name()))
	}
	return nil
}
