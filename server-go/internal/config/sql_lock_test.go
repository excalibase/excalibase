package config

import (
	"testing"
	"time"
)

// SQL run from Studio and MCP waits this long for a lock, and is retried this
// many times, before it says the table is busy (EXC-934).
func TestLoadDefaultsTheSQLRunnerLockBounds(t *testing.T) {
	t.Setenv("CORS_ORIGINS", "https://app.excalibase.io")

	cfg := Load()
	if cfg.SQLLockTimeout != 5*time.Second || cfg.SQLLockRetries != 3 {
		t.Errorf("got timeout=%v retries=%d, want 5s and 3", cfg.SQLLockTimeout, cfg.SQLLockRetries)
	}
}

func TestLoadReadsTheSQLRunnerLockBounds(t *testing.T) {
	t.Setenv("CORS_ORIGINS", "https://app.excalibase.io")
	t.Setenv("EXCALIBASE_SQL_LOCK_TIMEOUT_MS", "2500")
	t.Setenv("EXCALIBASE_SQL_LOCK_RETRIES", "0")

	cfg := Load()
	if cfg.SQLLockTimeout != 2500*time.Millisecond || cfg.SQLLockRetries != 0 {
		t.Errorf("got timeout=%v retries=%d, want 2.5s and 0", cfg.SQLLockTimeout, cfg.SQLLockRetries)
	}
}

func TestLoadNeverTakesNegativeLockRetries(t *testing.T) {
	t.Setenv("CORS_ORIGINS", "https://app.excalibase.io")
	t.Setenv("EXCALIBASE_SQL_LOCK_RETRIES", "-4")

	if got := Load().SQLLockRetries; got != 0 {
		t.Errorf("got %d, want 0", got)
	}
}
