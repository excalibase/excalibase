package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// DefaultSnapshotSpoolMaxBytes caps what DocumentDB exports stage on disk at
// once when SNAPSHOT_SPOOL_MAX_BYTES is unset. The chart and the single-host
// compose set it from the size of the spool volume they mount.
const DefaultSnapshotSpoolMaxBytes int64 = 1 << 30

// snapshotSpoolPath is SNAPSHOT_SPOOL_PATH, or a directory under the storage
// volume, never the container's own writable layer.
func snapshotSpoolPath(storagePath string) string {
	if path := strings.TrimSpace(os.Getenv("SNAPSHOT_SPOOL_PATH")); path != "" {
		return path
	}
	dir := filepath.Join(storagePath, "snapshot-spool")
	if abs, err := filepath.Abs(dir); err == nil {
		return abs
	}
	return dir
}

// snapshotSpoolMaxBytes is the variable's whole number, the default when
// unset, and -1 when it is anything else, so Validate can name it.
func snapshotSpoolMaxBytes() int64 {
	raw := strings.TrimSpace(os.Getenv("SNAPSHOT_SPOOL_MAX_BYTES"))
	if raw == "" {
		return DefaultSnapshotSpoolMaxBytes
	}
	size, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return -1
	}
	return size
}

func (c AppConfig) validateSnapshotSpool() error {
	if c.SnapshotSpoolPath != "" && !filepath.IsAbs(c.SnapshotSpoolPath) {
		return fmt.Errorf("SNAPSHOT_SPOOL_PATH %q must be an absolute path", c.SnapshotSpoolPath)
	}
	if c.SnapshotSpoolMaxBytes < 0 {
		return fmt.Errorf("SNAPSHOT_SPOOL_MAX_BYTES must be a number of bytes, 0 for no cap, got %d", c.SnapshotSpoolMaxBytes)
	}
	return nil
}
