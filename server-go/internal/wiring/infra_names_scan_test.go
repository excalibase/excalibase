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
// domain.InfraNames.
var inlineNameBuilders = []*regexp.Regexp{
	// projectID + "-postgres-rw", projectID+postgresClusterSuffix, MySQLVolumePrefix + projectID + "-mysql"
	regexp.MustCompile(`\b(?:\w+\.)?(?:\w*[pP]rojectID|newProject|TargetProjectID|ProjectName)\s*\+\s*(?:"-|\w*[sS]uffix\b)`),
	// fmt.Sprintf("%s-postgres-1.%s.svc", projectID, ...) and "excalibase-%s-mysql"
	regexp.MustCompile(`"[^"]*%s-(?:postgres|mysql|documentdb|cdc|network|backup|walg|(?:doc)?watcher|restore)`),
}

// A file listed here builds names that are not a database's: the reason is next to it.
var inlineNameAllowList = map[string]string{
	"internal/service/host_mysql_catalog.go": "run directory of a host MySQL server, keyed by its own id",
	"internal/sites/preview_access.go":       "key of a site-preview slot in the app-access table, not an infra object",
}

func TestNoInlineNameBuilders(t *testing.T) {
	for rel, count := range scanInlineBuilders(t) {
		if count > 0 {
			t.Errorf("%s builds %d infra names from the project id; use the stored name from domain.InfraNames", rel, count)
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

// Code that holds only a project id derives the names from it with
// NewInfraNames. That equals the stored names while the key never changes
// (EXC-947); each such site moves to the instance's stored names as its caller
// gains the instance. The count may only go down, except for a site that mints a new
// row: it names the row's infrastructure from the id it just made (the read replica
// create, EXC-956, is the 125th).
const derivationPointsBaseline = 125

func TestDerivationFromTheProjectIDOnlyShrinks(t *testing.T) {
	root := filepath.Join("..", "..")
	count := 0
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if err != nil || info.IsDir() || !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") || strings.HasPrefix(rel, "internal/domain/") {
			return err
		}
		source, readErr := os.ReadFile(path)
		count += countDerivations(string(source))
		return readErr
	})
	if err != nil {
		t.Fatal(err)
	}
	if count > derivationPointsBaseline {
		t.Errorf("%d NewInfraNames derivations from a project id, baseline %d: pass the instance's stored names instead", count, derivationPointsBaseline)
	}
	if count < derivationPointsBaseline {
		t.Errorf("%d derivations, baseline %d: lower derivationPointsBaseline", count, derivationPointsBaseline)
	}
}

// countDerivations counts the code lines that derive names from a project id,
// by NewInfraNames or by writing an InfraNames literal; comments do not count.
func countDerivations(source string) int {
	count := 0
	for _, line := range strings.Split(source, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "//") {
			continue
		}
		count += strings.Count(line, "NewInfraNames(") + strings.Count(line, "InfraNames{")
	}
	return count
}
