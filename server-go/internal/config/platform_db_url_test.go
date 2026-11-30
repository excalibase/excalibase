package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func envOf(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestPlatformDBURLComesFromTheEnvironment(t *testing.T) {
	got, err := platformDBURLFrom(envOf(map[string]string{"PLATFORM_DB_URL": "postgres://a"}), os.ReadFile)
	if err != nil || got != "postgres://a" {
		t.Fatalf("got %q, %v", got, err)
	}
}

// The single-host stack hands the URL over as a file on a volume only provisioning mounts, so the
// password is in no environment `docker inspect` prints.
func TestPlatformDBURLCanComeFromAFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "url")
	if err := os.WriteFile(file, []byte("postgres://platform:pw@postgres/db\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := platformDBURLFrom(envOf(map[string]string{"PLATFORM_DB_URL_FILE": file}), os.ReadFile)
	if err != nil || got != "postgres://platform:pw@postgres/db" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestPlatformDBURLRefusesTwoSourcesAndAnUnreadableOrEmptyFile(t *testing.T) {
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(empty, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	filled := filepath.Join(t.TempDir(), "filled")
	if err := os.WriteFile(filled, []byte("postgres://platform:pw@postgres/db"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, env := range map[string]map[string]string{
		"both":       {"PLATFORM_DB_URL": "postgres://a", "PLATFORM_DB_URL_FILE": filled},
		"no file":    {"PLATFORM_DB_URL_FILE": filepath.Join(t.TempDir(), "missing")},
		"empty file": {"PLATFORM_DB_URL_FILE": empty},
	} {
		if got, err := platformDBURLFrom(envOf(env), os.ReadFile); err == nil {
			t.Errorf("%s: got %q, want an error", name, got)
		}
	}
	if _, err := platformDBURLFrom(envOf(map[string]string{"PLATFORM_DB_URL_FILE": "x"}), func(string) ([]byte, error) { return nil, errors.New("denied") }); err == nil {
		t.Error("an unreadable file was accepted")
	}
}

func TestPlatformDBURLUnsetIsEmptyForTheCallerToRefuse(t *testing.T) {
	if got, err := platformDBURLFrom(envOf(nil), os.ReadFile); err != nil || got != "" {
		t.Fatalf("got %q, %v", got, err)
	}
}

// platformDBURL is what load() calls: it reads the process environment.
func TestPlatformDBURLReadsTheProcessEnvironment(t *testing.T) {
	t.Setenv("PLATFORM_DB_URL_FILE", "")
	t.Setenv("PLATFORM_DB_URL", "postgres://env")
	if got := platformDBURL(); got != "postgres://env" {
		t.Fatalf("got %q", got)
	}
	file := filepath.Join(t.TempDir(), "url")
	if err := os.WriteFile(file, []byte("postgres://file"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PLATFORM_DB_URL", "")
	t.Setenv("PLATFORM_DB_URL_FILE", file)
	if got := platformDBURL(); got != "postgres://file" {
		t.Fatalf("got %q", got)
	}
}
