package service

import (
	"errors"
	"strings"
	"testing"
)

func TestNormalizeVersion_ALongVersionIsRefused(t *testing.T) {
	if _, err := normalizeVersion(strings.Repeat("v", maxVersionLength)); err != nil {
		t.Fatalf("a version at the limit: %v", err)
	}
	if _, err := normalizeVersion(strings.Repeat("v", maxVersionLength+1)); !errors.Is(err, ErrMigrationInvalid) {
		t.Fatalf("err = %v, want ErrMigrationInvalid", err)
	}
}

func TestRefuseUnsafeScript_NamesWhatCannotRunInATransaction(t *testing.T) {
	err := refuseUnsafeScript("V1", "CREATE TABLE a (id int); CREATE INDEX CONCURRENTLY i ON a (id)")
	if !errors.Is(err, ErrMigrationInvalid) || !strings.Contains(err.Error(), "CONCURRENTLY") {
		t.Fatalf("err = %v", err)
	}
	if err := refuseUnsafeScript("", "VACUUM"); err != nil {
		t.Fatalf("an unversioned script is not checked: %v", err)
	}
}

func TestRefuseUnsafeScript_ASingleConcurrentIndexBuildIsAllowed(t *testing.T) {
	for _, script := range []string{"CREATE INDEX CONCURRENTLY i ON t (a)", "DROP INDEX CONCURRENTLY i;", "REINDEX INDEX CONCURRENTLY i"} {
		if err := refuseUnsafeScript("V1", script); err != nil {
			t.Errorf("%q: %v", script, err)
		}
	}
	if err := refuseUnsafeScript("V1", "CREATE TABLE a (id int); CREATE INDEX CONCURRENTLY i ON a (id)"); err == nil {
		t.Error("a concurrent build inside a longer script must be refused")
	}
}

func TestRefuseUnsafeScript_AVersionedConcurrentBuildMayNotSkipAnExistingIndex(t *testing.T) {
	err := refuseUnsafeScript("V7", "CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS u ON t (email)")
	if !errors.Is(err, ErrMigrationInvalid) || !strings.Contains(err.Error(), "IF NOT EXISTS") {
		t.Fatalf("err = %v", err)
	}
}
