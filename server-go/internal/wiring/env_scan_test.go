package wiring

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A setting read straight from the environment somewhere in the tree is a
// setting the boot-time wiring check never sees: it cannot know the feature
// exists, let alone that it is half-configured. So environment reads belong
// in internal/config, and every remaining one is listed here on purpose.
//
// The allow-list is per file. Adding an entry is a deliberate act; the
// reason each is here is written next to it.
var envReadAllowList = map[string]string{
	// The configuration package is where the environment is read. The whole
	// package is allowed, not one file: settings are grouped by subject as
	// they grow, and a new file there is the intended shape, not an escape.
	"internal/config/": "the one place settings are loaded",

	// The serverless waker (EXC-995) is its own small binary that links no configuration: it reads the
	// control plane's URL and its token file, nothing that selects a provider or turns a subsystem on.
	"cmd/waker/main.go": "the waker's control-plane URL and token file",

	// Test-only helpers (EXC-881): they read the testcontainers mirror variables CI sets, to start
	// images and k3s clusters from the GHCR mirror. Nothing in a running service uses them.
	"internal/testutil/k3smirror/k3smirror.go": "TESTCONTAINERS_* and mirror login settings for test clusters",

	// Local-development address overrides for a tenant connection. They are
	// pure tunables — nothing selects a provider or turns a subsystem on —
	// and each caller reads the same three through projectdb.Overrides.
	"internal/projectdb/opener.go":            "SCHEMA_DB_* development overrides",
	"internal/service/migration.go":           "SCHEMA_DB_* development overrides",
	"internal/service/database_probe.go":      "SCHEMA_DB_* development overrides",
	"internal/service/credential_rotation.go": "SCHEMA_DB_* development overrides, read through the same projectdb.Overrides as the probe",

	// Cluster and daemon discovery, which is the runtime's own environment
	// rather than platform configuration.
	"internal/k8s/client.go":                "KUBECONFIG discovery",
	"internal/k8s/deno_runtime.go":          "POD_NAMESPACE, the pod's own identity",
	"internal/provisioner/docker_client.go": "DOCKER_HOST discovery",
	"internal/imagepull/imagepull.go":       "finding the engine testcontainers will use, in EnsureLocal; production calls only Drain",

	// Operator tunables and one-off CLI subcommands in the entrypoint. None
	// of them selects a provider or enables a subsystem; the switches that
	// do were moved into internal/config.
	"cmd/s3gateway/main.go":           "the S3 gateway binary's own settings (it has no database and no internal/config), read once through run's getenv",
	"cmd/server/main.go":              "the REALTIME_PUBLICATION_NAME tunable and the unseal material",
	"cmd/server/wire_apps.go":         "the HOST_FIREWALL tunable",
	"cmd/server/wire_auth.go":         "the one-time SETUP_TOKEN and BOOTSTRAP_SERVICE_TOKEN secrets",
	"cmd/server/wire_backups.go":      "the BACKUP_S3_PATH_STYLE tunable and the Docker daemon's own DOCKER_HOST, DOCKER_CERT_PATH and DOCKER_TLS_VERIFY discovery",
	"cmd/server/wire_email.go":        "the RESEND_RATE_PER_SEC tunable",
	"cmd/server/wire_provisioning.go": "tunables (DELETION_WAIT_TIMEOUT, REALTIME_PUBLICATION_NAME)",
	"cmd/server/wire_storage.go":      "the STORAGE_REAP_GRACE tunable",

	// Seal material read by the vault at the moment it unseals, and the KMS
	// client's own SDK endpoint override. Both are secrets or SDK plumbing
	// rather than feature switches, and pkg/** is a standalone library.
	"pkg/vault/vault.go":     "VAULT_UNSEAL_KEY at unseal time",
	"pkg/kmsseal/kmsseal.go": "the KMS SDK endpoint override",
}

var envReadPattern = regexp.MustCompile(`os\.(Getenv|LookupEnv)\(`)

func TestEnvironmentIsReadInConfig(t *testing.T) {
	root := filepath.Join("..", "..")
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !envReadPattern.Match(body) {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		allowed := false
		for entry := range envReadAllowList {
			if rel == entry || (strings.HasSuffix(entry, "/") && strings.HasPrefix(rel, entry)) {
				allowed = true
				break
			}
		}
		if !allowed {
			t.Errorf("%s reads the environment directly; move the setting into internal/config "+
				"so the startup wiring check can see it, or add it to the allow-list with a reason", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
}

// An allow-list entry for a file that no longer reads the environment is
// stale and would hide the next one that appears there.
func TestEnvReadAllowListHasNoStaleEntries(t *testing.T) {
	root := filepath.Join("..", "..")
	for rel := range envReadAllowList {
		if strings.HasSuffix(rel, "/") {
			if !dirReadsEnvironment(t, filepath.Join(root, filepath.FromSlash(rel))) {
				t.Errorf("%s no longer reads the environment; drop its allow-list entry", rel)
			}
			continue
		}
		body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Errorf("%s is allow-listed but missing: %v", rel, err)
			continue
		}
		if !envReadPattern.Match(body) {
			t.Errorf("%s no longer reads the environment; drop its allow-list entry", rel)
		}
	}
}

// dirReadsEnvironment reports whether any Go file directly in dir reads the
// environment, so an allow-listed package is still earning its entry.
func dirReadsEnvironment(t *testing.T, dir string) bool {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Errorf("%s is allow-listed but missing: %v", dir, err)
		return true
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		if envReadPattern.Match(body) {
			return true
		}
	}
	return false
}
