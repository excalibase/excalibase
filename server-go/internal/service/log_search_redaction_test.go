package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A database's own log names the platform's object store when the archive step runs. A search must not be
// an oracle for those words: the term filters what the customer may read, never the raw line (EXC-1072).
const (
	archiveLine    = `{"level":"info","msg":"Executing barman-cloud-wal-archive","options":["--endpoint-url","https://0123456789abcdef0123456789abcdef.r2.cloudflarestorage.com","s3://excalibase-staging-backups/proj-1/wals"]}`
	checkpointLine = "LOG:  checkpoint complete: wrote 12 buffers"
)

var hiddenWords = []string{"excalibase-staging-backups", "0123456789abcdef", "r2.cloudflarestorage"}

// filteringLoki answers query_range as Loki does: the selector, then an optional |~ regex filter, newest line first.
type filteringLoki struct {
	lines   []string
	queries []string
	limits  []string
}

var lokiFilter = regexp.MustCompile(` \|~ ("(?:[^"\\]|\\.)*")$`)

func (f *filteringLoki) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query().Get("query")
	f.queries = append(f.queries, query)
	f.limits = append(f.limits, r.URL.Query().Get("limit"))
	filter := regexp.MustCompile("")
	if match := lokiFilter.FindStringSubmatch(query); match != nil {
		pattern, _ := strconv.Unquote(match[1])
		filter = regexp.MustCompile(pattern)
	}
	var values [][]string
	for i, line := range f.lines {
		if filter.MatchString(line) {
			values = append(values, []string{strconv.Itoa(1000 - i), line}) // newest first, as Loki answers backward
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"result": []map[string]any{{"values": values}}}})
}

func searchSources(t *testing.T) map[string]func(term string) string {
	t.Helper()
	raw := archiveLine + "\n" + checkpointLine + "\n"
	return map[string]func(string) string{
		"loki on kubernetes": func(term string) string {
			svc, _, _ := setupOpsTest(t)
			server := httptest.NewServer(&filteringLoki{lines: []string{archiveLine, checkpointLine}})
			defer server.Close()
			svc.SetLokiURL(server.URL)
			return mustSearch(t, svc, testOpsDB, term)
		},
		"pod log on kubernetes": func(term string) string {
			svc, _, mock := setupOpsTest(t)
			mock.PodLogs[testOpsDBNS+"/ops-db-postgres-1"] = raw
			return mustSearch(t, svc, testOpsDB, term)
		},
		"stored logs of a single host": func(term string) string {
			svc := singleHostLogService(t, domain.PostgreSQL)
			server := httptest.NewServer(&filteringLoki{lines: []string{archiveLine, checkpointLine}})
			defer server.Close()
			svc.SetHostLogStore(server.URL)
			return mustSearch(t, svc, "host-a", term)
		},
		"engine log of a single host": func(term string) string {
			svc := singleHostLogService(t, domain.PostgreSQL)
			svc.SetSingleHostLogs(&engineLogs{out: raw})
			return mustSearch(t, svc, "host-a", term)
		},
	}
}

func mustSearch(t *testing.T, svc *ProvisioningService, project, term string) string {
	t.Helper()
	page, err := svc.SearchProjectLogs(context.Background(), project, LogSearch{Lines: 50, Term: term, Since: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	return page.Lines
}

func TestSearchingForAHiddenWordFindsNothingOnEverySource(t *testing.T) {
	for name, search := range searchSources(t) {
		t.Run(name, func(t *testing.T) {
			for _, word := range hiddenWords {
				if got := search(word); got != "" {
					t.Errorf("a search for %q answered a line: %q", word, got)
				}
			}
		})
	}
}

// The control: the same line is found by a word that is not hidden, and is shown without the store's names.
func TestTheSameLineIsFoundByAnOrdinaryWordAndShownRedacted(t *testing.T) {
	for name, search := range searchSources(t) {
		t.Run(name, func(t *testing.T) {
			got := search("barman-cloud")
			if !strings.Contains(got, "barman-cloud-wal-archive") {
				t.Fatalf("the archive line was not found: %q", got)
			}
			for _, word := range hiddenWords {
				if strings.Contains(got, word) {
					t.Errorf("%q reached the customer: %q", word, got)
				}
			}
			if got := search("checkpoint"); got != checkpointLine+"\n" {
				t.Errorf("an ordinary line must stay as it is: %q", got)
			}
		})
	}
}

func TestSearchWithoutATermShowsTheArchiveLineRedacted(t *testing.T) {
	for name, search := range searchSources(t) {
		t.Run(name, func(t *testing.T) {
			got := search("")
			for _, word := range hiddenWords {
				if strings.Contains(got, word) {
					t.Errorf("%q reached the customer: %q", word, got)
				}
			}
			if !strings.Contains(got, "checkpoint complete") {
				t.Errorf("the other line is missing: %q", got)
			}
		})
	}
}

// The term is not sent to Loki (it would drop the lines before they are redacted); a filtered search reads the
// full 5000 lines, then cuts to the lines asked for after the filter (lead decision Q4).
func TestAFilteredLokiSearchReadsTheWholeWindowThenFilters(t *testing.T) {
	svc, _, _ := setupOpsTest(t)
	loki := &filteringLoki{lines: []string{"match one", "other", "match two", "match three"}}
	server := httptest.NewServer(loki)
	defer server.Close()
	svc.SetLokiURL(server.URL)

	page, err := svc.SearchProjectLogs(context.Background(), testOpsDB, LogSearch{Lines: 2, Term: "match"})
	if err != nil {
		t.Fatal(err)
	}
	if len(loki.queries) != 1 || strings.Contains(loki.queries[0], "match") {
		t.Fatalf("the term reached Loki: %q", loki.queries)
	}
	if loki.limits[0] != "5000" {
		t.Errorf("limit = %s, want the 5000 cap while a term filters", loki.limits[0])
	}
	if page.Lines != "match one\nmatch two\n" {
		t.Errorf("lines = %q, want the first two matches", page.Lines)
	}
	if _, err := svc.SearchProjectLogs(context.Background(), testOpsDB, LogSearch{Lines: 20}); err != nil || loki.limits[1] != "20" {
		t.Errorf("without a term Loki is asked for %s lines (err %v), want 20", loki.limits[1], err)
	}
}

// Everything redacted stays in the project's own words: a project's own table names are not store words.
func TestAProjectsOwnWordsAreNotHidden(t *testing.T) {
	svc, _, mock := setupOpsTest(t)
	mock.PodLogs[testOpsDBNS+"/ops-db-postgres-1"] = "ERROR:  relation \"backups\" does not exist\n"
	if got := mustSearch(t, svc, testOpsDB, "backups"); !strings.Contains(got, `relation "backups"`) {
		t.Fatalf("a customer's own word was hidden: %q", got)
	}
}

func TestCutLogLinesKeepsTheNewestEnd(t *testing.T) {
	cases := []struct {
		name        string
		logs        string
		n           int
		newestFirst bool
		want        string
	}{
		{"newest first keeps the head", "c\nb\na\n", 2, true, "c\nb\n"},
		{"oldest first keeps the tail", "a\nb\nc\n", 2, false, "b\nc\n"},
		{"within the limit is untouched", "a\nb", 5, false, "a\nb"},
		{"no trailing newline, tail", "a\nb\nc", 2, false, "b\nc\n"},
	}
	for _, tc := range cases {
		if got := cutLogLines(tc.logs, tc.n, tc.newestFirst); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
