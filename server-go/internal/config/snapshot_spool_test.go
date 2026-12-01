package config

import (
	"path/filepath"
	"testing"
)

func TestSnapshotSpoolDefaultsToADirectoryUnderTheStoragePath(t *testing.T) {
	t.Setenv("STORAGE_PATH", "/data")
	t.Setenv("SNAPSHOT_SPOOL_PATH", "")
	t.Setenv("SNAPSHOT_SPOOL_MAX_BYTES", "")
	cfg := Load()
	if want := filepath.Join("/data", "snapshot-spool"); cfg.SnapshotSpoolPath != want {
		t.Errorf("path = %q, want %q", cfg.SnapshotSpoolPath, want)
	}
	if cfg.SnapshotSpoolMaxBytes != DefaultSnapshotSpoolMaxBytes {
		t.Errorf("max = %d, want %d", cfg.SnapshotSpoolMaxBytes, DefaultSnapshotSpoolMaxBytes)
	}
}

func TestSnapshotSpoolIsConfigurable(t *testing.T) {
	t.Setenv("SNAPSHOT_SPOOL_PATH", "/var/spool/snapshots/spool")
	t.Setenv("SNAPSHOT_SPOOL_MAX_BYTES", "1048576")
	cfg := Load()
	if cfg.SnapshotSpoolPath != "/var/spool/snapshots/spool" || cfg.SnapshotSpoolMaxBytes != 1048576 {
		t.Errorf("got %q %d", cfg.SnapshotSpoolPath, cfg.SnapshotSpoolMaxBytes)
	}
}

func TestValidateSnapshotSpoolRefusesWhatCannotBeASpool(t *testing.T) {
	for _, cfg := range []AppConfig{
		{SnapshotSpoolPath: "relative/dir", SnapshotSpoolMaxBytes: 1},
		{SnapshotSpoolPath: "/spool", SnapshotSpoolMaxBytes: -1},
	} {
		if err := cfg.validateSnapshotSpool(); err == nil {
			t.Errorf("%+v passed validation", cfg)
		}
	}
	if err := (AppConfig{SnapshotSpoolPath: "/spool", SnapshotSpoolMaxBytes: 1}).validateSnapshotSpool(); err != nil {
		t.Errorf("a good spool refused: %v", err)
	}
}

func TestLoadMarksAJunkSpoolSizeInvalid(t *testing.T) {
	t.Setenv("SNAPSHOT_SPOOL_MAX_BYTES", "lots")
	if err := Load().validateSnapshotSpool(); err == nil {
		t.Error("a junk size passed validation")
	}
}
