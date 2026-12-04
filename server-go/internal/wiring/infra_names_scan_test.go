package wiring

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A database's infrastructure names are stored per database (EXC-947). A name
// built from the project id at the point of use would stop matching the
// cluster the day a database's public id changes. Names come from
// domain.InfraNames; the baseline below lists what is not moved yet.
var inlineNameBuilders = []*regexp.Regexp{
	// projectID + "-postgres-rw", projectID+postgresClusterSuffix, MySQLVolumePrefix + projectID + "-mysql"
	regexp.MustCompile(`\b(?:\w+\.)?(?:[pP]rojectID|newProject|TargetProjectID)\s*\+\s*(?:"-|\w*[sS]uffix\b)`),
	// fmt.Sprintf("%s-postgres-rw.%s.svc", projectID, ...) and "excalibase-%s-mysql"
	regexp.MustCompile(`"(?:excalibase-)?%s-(?:postgres|mysql|documentdb|cdc|network|backup|walg|watcher|restore)`),
}

// A file listed here builds names that are not a database's: the reason is next to it.
var inlineNameAllowList = map[string]string{
	"internal/service/host_mysql_catalog.go": "run directory of a host MySQL server, keyed by its own id",
	"internal/sites/preview_access.go":       "key of a site-preview slot in the app-access table, not an infra object",
}

// Files still deriving names from the project id, with how many lines each.
// The count may only go down, and a file that reaches zero must leave the list.
var inlineNameBaseline = map[string]int{
	"cmd/server/cli.go":                               1,
	"internal/domain/db_endpoint.go":                  1,
	"internal/domain/db_read_address.go":              2,
	"internal/domain/documentdb_endpoint.go":          1,
	"internal/k8s/backup_suspend.go":                  2,
	"internal/k8s/barman_cloud.go":                    2,
	"internal/k8s/crd_builder.go":                     6,
	"internal/k8s/db_public_ingress.go":               2,
	"internal/k8s/documentdb_endpoint.go":             2,
	"internal/k8s/mock.go":                            2,
	"internal/k8s/moco_cluster.go":                    1,
	"internal/provisioner/docker_documentdb.go":       2,
	"internal/provisioner/docker_mysql_spec.go":       2,
	"internal/provisioner/docker_watcher.go":          1,
	"internal/provisioner/postgresql.go":              14,
	"internal/provisioner/watcher_cert.go":            2,
	"internal/service/backup_adapter_k8s_in_place.go": 1,
	"internal/service/backup_runner_walg.go":          1,
	"internal/service/db_read_address.go":             1,
	"internal/service/metrics.go":                     1,
	"internal/service/network_policy.go":              1,
	"internal/service/owner_secret.go":                1,
	"internal/service/platform_role_certs.go":         1,
	"internal/service/platform_schema_reconcile.go":   1,
	"internal/service/project_registration.go":        1,
	"internal/service/provisioning_ops.go":            3,
}

func TestNoNewInlineNameBuilders(t *testing.T) {
	found := scanInlineBuilders(t)
	for rel, count := range found {
		if count > inlineNameBaseline[rel] {
			t.Errorf("%s builds %d infra names from the project id (baseline %d); use the stored name from domain.InfraNames", rel, count, inlineNameBaseline[rel])
		}
	}
	for rel, allowed := range inlineNameBaseline {
		if found[rel] < allowed {
			t.Errorf("%s now builds %d (baseline %d): lower the baseline", rel, found[rel], allowed)
		}
	}
}

// scanInlineBuilders counts, per non-test source file, the lines that build a name from a project id.
func scanInlineBuilders(t *testing.T) map[string]int {
	t.Helper()
	root := filepath.Join("..", "..")
	found := map[string]int{}
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if err != nil || info.IsDir() || !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return err
		}
		if _, ok := inlineNameAllowList[rel]; ok {
			return nil
		}
		source, readErr := os.ReadFile(path)
		found[rel] = countInlineBuilders(string(source))
		return readErr
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func countInlineBuilders(source string) int {
	count := 0
	for _, line := range strings.Split(source, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "//") || strings.Contains(line, ".Infra.") {
			continue
		}
		for _, builder := range inlineNameBuilders {
			if builder.MatchString(line) {
				count++
				break
			}
		}
	}
	return count
}
