package helpbot

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fixtureDocs = "testdata/docs.json"

func testIndex(t *testing.T) *index {
	t.Helper()
	idx, err := loadIndex(fixtureDocs)
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

// The bot never starts on missing or empty docs.
func TestLoadIndexRefusesMissingOrEmptyDocs(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{"empty": "[]", "broken": "{"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadIndex(path); err == nil {
			t.Errorf("%s docs were accepted", name)
		}
	}
	if _, err := loadIndex(filepath.Join(dir, "absent")); err == nil {
		t.Error("absent docs were accepted")
	}
}

func TestSearchFindsTheRightPages(t *testing.T) {
	cases := map[string]string{
		"How do I restore a backup of my project?":  "backup",
		"How can my end users sign in with OAuth?":  "/auth/",
		"How do I filter rows in the REST API?":     "/rest/",
		"How do I publish a static site?":           "/sites/",
		"Self-host with Docker on a single machine": "/self-hosting/",
	}
	for question, want := range cases {
		hits := search(testIndex(t), question)
		var urls []string
		for _, hit := range hits {
			urls = append(urls, hit.URL)
		}
		if !strings.Contains(strings.Join(urls, " "), want) {
			t.Errorf("%q: no %s page in %v", question, want, urls)
		}
	}
}

func TestSearchIsBounded(t *testing.T) {
	hits := search(testIndex(t), "project database api backup auth storage site function rest graphql")
	total := 0
	for _, hit := range hits {
		total += len(hit.Text)
	}
	if len(hits) == 0 || len(hits) > maxSections || total > maxSectionBytes {
		t.Fatalf("%d sections, %d bytes", len(hits), total)
	}
	if got := search(testIndex(t), "the and of a"); len(got) != 0 {
		t.Fatalf("stop words alone match nothing, got %d", len(got))
	}
}
