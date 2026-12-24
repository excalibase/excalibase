package config

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Kubernetes gives every pod variables named after the Services of its namespace: a Service "studio" sets
// STUDIO_PORT=tcp://10.0.0.1:80 and STUDIO_SERVICE_HOST. A setting of ours with such a name is never empty there,
// and provisioning did not start on any cluster because of one. The Services are the platform chart's.
var serviceLinkName = regexp.MustCompile(`"(AUTH|AUTH_PODS|AUTH_REQUEST_METRICS|GRAPHQL|GRAPHQL_REQUEST_METRICS|LOKI|NATS|PLATFORM_DB_(?:R|RO|RW)|PROVISIONING|S3_GATEWAY|STUDIO|WAKER)_(PORT|PORT_[0-9]+_[A-Z_]+|SERVICE_(?:HOST|PORT[A-Z0-9_]*))"`)

func TestNoSettingHasANameKubernetesSets(t *testing.T) {
	for name, clash := range map[string]bool{
		`"STUDIO_PORT"`: true, `"NATS_SERVICE_HOST"`: true, `"PLATFORM_DB_RW_PORT_5432_TCP"`: true,
		`"STUDIO_LISTEN_PORT"`: false, `"PUBLIC_PORT"`: false,
	} {
		if serviceLinkName.MatchString(name) != clash {
			t.Errorf("%s: clash = %v, want %v", name, !clash, clash)
		}
	}
	sources := ownSources(t, "../../cmd", "../../internal")
	if len(sources) < 500 {
		t.Fatalf("found only %d files", len(sources))
	}
	for _, path := range sources {
		body, err := os.ReadFile(path) //nolint:gosec // our own sources
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range serviceLinkName.FindAllString(string(body), -1) {
			t.Errorf("%s reads %s, which Kubernetes sets for the Service of that name", path, name)
		}
	}
}

// ownSources are the Go files under roots, tests left out.
func ownSources(t *testing.T, roots ...string) []string {
	t.Helper()
	var sources []string
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
			if strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
				sources = append(sources, path)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return sources
}
