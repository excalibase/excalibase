package service

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
)

// ErrSnapshotSpoolFull is a DocumentDB export that needs more staging space than the
// spool has. The spool is a bounded volume, never the container's own layer.
var ErrSnapshotSpoolFull = errors.New("the snapshot spool is full; retry when other exports have finished, or export fewer tables")

const snapshotSpoolErrFormat = "snapshot spool: %w"

// snapshotSpoolPrefix names every file the spool makes, so a purge touches nothing else.
const snapshotSpoolPrefix = ".snapshot-"

// snapshotSpool is where a DocumentDB export stages each file, because a tar header
// needs the size first. dir is empty for the system temp directory; maxBytes
// caps what every export together holds, 0 for no cap.
type snapshotSpool struct {
	dir      string
	maxBytes int64
	used     atomic.Int64
}

// snapshotSpoolFile is one staged file, counted against the spool while it exists.
type snapshotSpoolFile struct {
	file    *os.File
	spool   *snapshotSpool
	written int64
}

func (s *snapshotSpool) create() (*snapshotSpoolFile, error) {
	if s.dir != "" {
		if err := os.MkdirAll(s.dir, 0o700); err != nil {
			return nil, fmt.Errorf(snapshotSpoolErrFormat, err)
		}
	}
	file, err := os.CreateTemp(s.dir, snapshotSpoolPrefix+"*")
	if err != nil {
		return nil, snapshotSpoolError(err)
	}
	return &snapshotSpoolFile{file: file, spool: s}, nil
}

func (f *snapshotSpoolFile) Write(p []byte) (int, error) {
	if limit := f.spool.maxBytes; limit > 0 && f.spool.used.Add(int64(len(p))) > limit {
		f.spool.used.Add(-int64(len(p)))
		return 0, ErrSnapshotSpoolFull
	}
	n, err := f.file.Write(p)
	f.written += int64(n)
	if short := len(p) - n; short > 0 && f.spool.maxBytes > 0 {
		f.spool.used.Add(-int64(short))
	}
	return n, snapshotSpoolError(err)
}

// rewind returns the staged size and positions the file for reading.
func (f *snapshotSpoolFile) rewind() (int64, error) {
	if _, err := f.file.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	return f.written, nil
}

// discard closes and removes the file and gives its bytes back.
func (f *snapshotSpoolFile) discard() {
	_ = f.file.Close()
	_ = os.Remove(f.file.Name())
	if f.spool.maxBytes > 0 {
		f.spool.used.Add(-f.written)
	}
}

// purge removes every spool file in the directory; a missing directory is empty.
func (s *snapshotSpool) purge() error {
	if s.dir == "" {
		return nil
	}
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf(snapshotSpoolErrFormat, err)
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), snapshotSpoolPrefix) {
			continue
		}
		if err := os.Remove(filepath.Join(s.dir, entry.Name())); err != nil {
			return fmt.Errorf(snapshotSpoolErrFormat, err)
		}
	}
	return nil
}

// snapshotSpoolError turns a disk-full error into ErrSnapshotSpoolFull.
func snapshotSpoolError(err error) error {
	if errors.Is(err, syscall.ENOSPC) {
		return ErrSnapshotSpoolFull
	}
	return err
}
