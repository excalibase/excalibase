package service

import (
	"context"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/testutil"
)

func (h *rotationHarness) fileReader() {
	h.vault.data[rotReaderCurrent] = map[string]string{
		"host": "h.local", "port": "5432", "database": "app",
		"username": roleReader, "password": testutil.FixturePassword(roleReader),
	}
}

// EXC-1090: the dialog promises the read-only login's password changes too, so the answer to a reset
// carries the new one, this once, equal to what the vault now holds.
func TestRotateCredentialsShowsTheReaderPasswordOnce(t *testing.T) {
	h := newRotationHarness(t)
	h.fileReader()

	answer, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if err != nil {
		t.Fatalf("RotateCredentials: %v", err)
	}
	filed := h.vault.data[rotReaderCurrent]["password"]
	if filed == testutil.FixturePassword(roleReader) {
		t.Fatal("the reader was not rotated")
	}
	if answer.ReaderUsername != roleReader || answer.ReaderPassword != filed || filed == "" {
		t.Errorf("reader in answer = %q/%q, want %q and the filed password", answer.ReaderUsername, answer.ReaderPassword, roleReader)
	}
	if strings.Contains(answer.ConnectionURL, answer.ReaderPassword) || strings.Contains(answer.ConnectionURL, answer.Password) {
		t.Error("the connection url carries a password")
	}
	later, err := h.svc.GetCredentials(context.Background(), rotProject)
	if err != nil {
		t.Fatalf("GetCredentials: %v", err)
	}
	if later.Password != "" || later.ReaderPassword != "" {
		t.Error("a later read of the credentials still shows a password")
	}
}

func TestRotateCredentialsWithNoReaderFiledShowsNone(t *testing.T) {
	h := newRotationHarness(t)

	answer, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if err != nil {
		t.Fatalf("RotateCredentials: %v", err)
	}
	if answer.ReaderUsername != "" || answer.ReaderPassword != "" {
		t.Errorf("answer names a reader that is not filed: %q", answer.ReaderUsername)
	}
}
