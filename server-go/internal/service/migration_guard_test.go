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
	err := refuseUnsafeScript("V1", "CREATE INDEX CONCURRENTLY i ON t (a)")
	if !errors.Is(err, ErrMigrationInvalid) || !strings.Contains(err.Error(), "CONCURRENTLY") {
		t.Fatalf("err = %v", err)
	}
	if err := refuseUnsafeScript("", "VACUUM"); err != nil {
		t.Fatalf("an unversioned script is not checked: %v", err)
	}
}
