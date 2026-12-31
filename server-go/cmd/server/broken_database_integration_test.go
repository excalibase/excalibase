//go:build integration

package main

import (
	"bytes"
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
	"github.com/excalibase/provisioning-poc/internal/testutil/querycount"
)

// driverText is what no answer may show: our database's address, or the driver's own words.
var driverText = regexp.MustCompile(`dial tcp|read tcp|write tcp|127\.0\.0\.1:\d|connection re|bad connection|pq: |SQLSTATE|sql: |"EOF"|broken pipe`)

const tryAgain = `"service temporarily unavailable; try again"`

// mayBeSaved is what a write reads: it is never invited to be sent again (EXC-1447).
const mayBeSaved = `"the connection to the database was lost; if you were changing something, check whether the change was applied before repeating it"`

// saysWhatABreakMay holds a broken answer to its method: a read may be sent again, anything else may not.
func saysWhatABreakMay(method string, got *httptest.ResponseRecorder) bool {
	body, after := got.Body.String(), got.Header().Get("Retry-After")
	if got.Code != http.StatusServiceUnavailable {
		return false
	}
	if method == http.MethodGet || method == http.MethodHead {
		return strings.Contains(body, tryAgain) && after != ""
	}
	return strings.Contains(body, mayBeSaved) && after == ""
}

func (w *pgWorld) answerOf(token, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	recorder := httptest.NewRecorder()
	w.router.ServeHTTP(recorder, req)
	return recorder
}

// refusedUnstarted is a write refused before anything of it was sent or saved: it may be sent again.
func refusedUnstarted(got *httptest.ResponseRecorder) bool {
	return got.Code == http.StatusServiceUnavailable && got.Header().Get("Retry-After") != "" &&
		!strings.Contains(got.Body.String(), mayBeSaved)
}

// steadyCounts has a request run the same statements every time, however slow the machine, so that the k-th
// is the same one in every run: the guard keeps no answer for 5 s, and no token signed in so far is due for
// its once-a-minute last_used write. It is called after the last sign-in.
func steadyCounts(t *testing.T, w *pgWorld, deps *handlerDeps) {
	t.Helper()
	deps.orgGuard.WithServingTTL(0)
	w.router = buildRouter(config.AppConfig{DeploymentMode: "cloud", AppHostingEnabled: true}, w.store, w.store, deps)
	if _, err := w.store.DB().Exec(`UPDATE access_tokens SET last_used = now() + interval '1 day'`); err != nil {
		t.Fatal(err)
	}
}

// brokenAnswer holds the answer to a request whose k-th statement was cut.
func brokenAnswer(t *testing.T, method string, k int64, cut bool, healthy int, got *httptest.ResponseRecorder) {
	t.Helper()
	body := got.Body.String()
	if driverText.MatchString(body) {
		t.Errorf("cut at statement %d: %d shows the driver's text: %s", k, got.Code, body)
	}
	if !cut || (got.Code == healthy && got.Code < 300) {
		return
	}
	if !saysWhatABreakMay(method, got) && !refusedUnstarted(got) {
		t.Errorf("cut at statement %d: %d (Retry-After %q) %s", k, got.Code, got.Header().Get("Retry-After"), body)
	}
}

// EXC-1447: the platform's database is cut at every statement of a route. The answer is the healthy one
// (the statement was not needed) or "try again", and the next request is the normal one.
func TestADatabaseConnectionThatBreaksAnswersTryAgain(t *testing.T) {
	w, relay, token, org, first := studioWorld(t, 1)
	steadyCounts(t, w, w.deps())
	project := "/api/orgs/" + org + "/projects/" + first.key
	routes := []struct{ name, method, path, body string }{
		{"org members", http.MethodGet, "/api/orgs/" + org + "/members/", ""},
		{"org invites", http.MethodGet, "/api/orgs/" + org + "/invites", ""},
		{"project members", http.MethodGet, project + "/members/", ""},
		{"retained backups", http.MethodGet, "/api/orgs/" + org + "/retained-backups", ""},
		{"deletion protection", http.MethodPatch, "/api/provision/" + first.key + "/deletion-protection", `{"enabled":true}`},
		{"audit log", http.MethodPost, "/api/provision/" + first.key + "/audit/enable", `{"enabled":true,"settings":{"pgaudit.log":"ddl"}}`},
	}
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			before := relay.Statements()
			healthy := w.answerOf(token, route.method, route.path, route.body)
			statements := relay.Statements() - before
			if statements == 0 || healthy.Code == http.StatusNotFound {
				t.Fatalf("the route reads nothing or is not there: %d %s", healthy.Code, healthy.Body)
			}
			t.Logf("healthy %d over %d statements: %.150s", healthy.Code, statements, healthy.Body)
			for k := int64(1); k <= statements; k++ {
				relay.CutAt(k)
				got := w.answerOf(token, route.method, route.path, route.body)
				cut := relay.Cut()
				relay.Heal()
				brokenAnswer(t, route.method, k, cut, healthy.Code, got)
			}
			if after := w.answerOf(token, route.method, route.path, route.body); after.Code != healthy.Code {
				t.Errorf("the request after: %d %s, healthy was %d", after.Code, after.Body, healthy.Code)
			}
		})
	}
}

// Somebody without rights learns nothing from a break, and what is missing stays missing.
func TestABrokenConnectionTellsAnOutsiderNothingAndMissingStaysNotFound(t *testing.T) {
	w, relay, token, org, first := studioWorld(t, 1)
	outsider := w.signUp("outsider")
	present, missing := "/api/orgs/"+org+"/projects/"+first.key+"/members/", "/api/orgs/"+org+"/projects/prj-nothere/members/"
	for k := int64(1); k <= 6; k++ {
		answers := []string{}
		for _, path := range []string{present, missing} {
			relay.CutAt(k)
			got := w.answerOf(outsider.session, http.MethodGet, path, "")
			relay.Heal()
			if (got.Code != http.StatusNotFound && got.Code != http.StatusServiceUnavailable) || driverText.MatchString(got.Body.String()) {
				t.Errorf("cut at %d, outsider on %s: %d %s", k, path, got.Code, got.Body)
			}
			answers = append(answers, got.Body.String())
		}
		// At the first statement neither has been looked up, so the two read the same.
		if k == 1 && answers[0] != answers[1] {
			t.Errorf("the first statement cut tells a present project from a missing one: %q / %q", answers[0], answers[1])
		}
	}
	for _, who := range []string{token, outsider.session} {
		if got := w.answerOf(who, http.MethodGet, missing, ""); got.Code != http.StatusNotFound {
			t.Errorf("a missing project on a healthy database: %d %s", got.Code, got.Body)
		}
	}
}

// EXC-1447: a platform database with no connection to give is "try again" too, and the next request works.
func TestARefusedPlatformConnectionAnswersTryAgain(t *testing.T) {
	w, relay, token, org, _ := studioWorld(t, 1)
	path := "/api/orgs/" + org + "/members/"
	relay.CutAt(1)
	_ = w.answerOf(token, http.MethodGet, path, "")
	// Still away: every new connection is refused.
	got := w.answerOf(token, http.MethodGet, path, "")
	if got.Code != http.StatusServiceUnavailable || !strings.Contains(got.Body.String(), tryAgain) || got.Header().Get("Retry-After") == "" {
		t.Errorf("database away: %d %s", got.Code, got.Body)
	}
	relay.Heal()
	if after := w.answerOf(token, http.MethodGet, path, ""); after.Code != http.StatusOK {
		t.Errorf("database back: %d %s", after.Code, after.Body)
	}
}

// besideTheRelay is a world whose test reads and tidies the database directly: what cuts the server's
// connections must not cut the test's own.
func besideTheRelay(t *testing.T) (*pgWorld, *querycount.Counter, *sql.DB) {
	t.Helper()
	_, dsn := pgstore.NewWithURL(t)
	relayed, relay := querycount.Relay(t, dsn)
	store, err := postgres.Open(relayed, 10, false)
	if err != nil {
		t.Fatal(err)
	}
	direct, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = direct.Close(), store.Close() })
	// No connection is kept: a request must not meet one that the last lost answer cut.
	store.DB().SetMaxIdleConns(0)
	return newPGWorldOn(t, store), relay, direct
}

func rowsOf(t *testing.T, db *sql.DB, table string) (n int) {
	t.Helper()
	if err := db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// loseEachAnswer repeats a write, losing the answer of its k-th statement.
func loseEachAnswer(t *testing.T, db *sql.DB, relay *querycount.Counter, table string, send func(int64) *httptest.ResponseRecorder) {
	t.Helper()
	before := relay.Statements()
	if healthy := send(0); healthy.Code != http.StatusCreated {
		t.Fatalf("healthy: %d %s", healthy.Code, healthy.Body)
	}
	statements := relay.Statements() - before
	// Some runs take a statement or two more than the first did.
	for k := int64(1); k <= statements+2; k++ {
		if _, err := db.Exec(`DELETE FROM access_tokens WHERE name LIKE 'lost%'`); err != nil {
			t.Fatal(err)
		}
		had := rowsOf(t, db, table)
		relay.LoseAnswerAt(k)
		got := send(k)
		relay.Heal()
		if got.Code < 300 {
			continue
		}
		saved := rowsOf(t, db, table) > had
		// Only a run that saved nothing may be invited to send it again.
		if !saysWhatABreakMay(http.MethodPost, got) && (saved || !refusedUnstarted(got)) {
			t.Errorf("answer %d lost, saved=%v: %d (Retry-After %q) %s", k, saved, got.Code, got.Header().Get("Retry-After"), got.Body)
		}
	}
}

// loseTheSave loses the answer of the COMMIT that saves the row. The row is there, so no answer may say
// that it is not, and none may say that all is well.
func loseTheSave(t *testing.T, db *sql.DB, relay *querycount.Counter, table string, send func(int64) *httptest.ResponseRecorder) {
	t.Helper()
	had := rowsOf(t, db, table)
	relay.LoseAnswerOfSave("INSERT INTO " + table + " ")
	got := send(1000)
	lost := relay.Cut()
	relay.Heal()
	if saved := rowsOf(t, db, table) > had; !lost || !saved {
		t.Fatalf("the case was not reached: answer lost=%v, row saved=%v: %d %s", lost, saved, got.Code, got.Body)
	}
	if !saysWhatABreakMay(http.MethodPost, got) {
		t.Errorf("saved, and its answer lost: %d (Retry-After %q) %s", got.Code, got.Header().Get("Retry-After"), got.Body)
	}
}

// EXC-1447: the write reaches the database and only its answer is lost. It is saved, so the answer says
// that it may have been and asks to look first; nothing invites a second one.
func TestAWriteWhoseAnswerIsLostSaysItMayHaveBeenSaved(t *testing.T) {
	w, relay, db := besideTheRelay(t)
	owner := w.signUp("lost-owner")
	org, token := w.createOrg(owner, "lost-org"), owner.session
	if _, err := db.Exec(`UPDATE orgs SET tier = 'ENTERPRISE' WHERE id = $1`, org); err != nil {
		t.Fatal(err)
	}
	first := w.project(owner, org, "first")
	// The world's metrics keys are a fake's: these go to the platform database, as the server's do.
	deps := w.deps()
	deps.metricsKeysHandler = newMetricsKeysHandler(w.store)
	steadyCounts(t, w, deps)
	for _, route := range []struct{ name, table, path, body string }{
		{"project", "projects", "/api/projects", `{"orgId":"` + org + `","name":"lost%d"}`},
		{"metrics key", "access_tokens", "/api/projects/" + first.key + "/metrics-keys/", `{"name":"lost%d"}`},
	} {
		t.Run(route.name, func(t *testing.T) {
			send := func(i int64) *httptest.ResponseRecorder {
				return w.answerOf(token, http.MethodPost, route.path, fmt.Sprintf(route.body, i))
			}
			loseEachAnswer(t, db, relay, route.table, send)
			loseTheSave(t, db, relay, route.table, send)
		})
	}
}

// EXC-1447: whoever runs the platform reads which request broke and why, without its query.
func TestTheLogNamesTheRequestAndTheCauseOfABreak(t *testing.T) {
	w, relay, token, org, _ := studioWorld(t, 1)
	steadyCounts(t, w, w.deps())
	path := "/api/orgs/" + org + "/members/"
	cause := regexp.MustCompile(`method=GET path=` + regexp.QuoteMeta(path) + ` last_connection_error=.*(EOF|connection|pipe)`)
	before := relay.Statements()
	w.answerOf(token, http.MethodGet, path, "")
	statements := relay.Statements() - before
	for k := int64(1); k <= statements; k++ {
		var logged bytes.Buffer
		log.SetOutput(&logged)
		relay.CutAt(k)
		got := w.answerOf(token, http.MethodGet, path+"?secret=hunter2", "")
		relay.Heal()
		log.SetOutput(os.Stderr)
		if got.Code != http.StatusServiceUnavailable {
			t.Fatalf("cut at %d: %d %s", k, got.Code, got.Body)
		}
		lines := []string{}
		for line := range strings.Lines(logged.String()) {
			if strings.Contains(line, "the platform database broke") {
				lines = append(lines, line)
			}
		}
		if len(lines) != 1 || !cause.MatchString(lines[0]) || strings.Contains(lines[0], "hunter2") {
			t.Errorf("cut at %d: %q", k, lines)
		}
	}
}

type cutWrite struct{ name, method, path, body, state string }

// refusedAfterEachCut cuts route at each of its statements and holds each refusal to what was saved.
func refusedAfterEachCut(t *testing.T, w *pgWorld, relay *querycount.Counter, db *sql.DB, token string, route cutWrite) {
	t.Helper()
	state := func() (value string) {
		if err := db.QueryRow(route.state).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	send := func(i int64) *httptest.ResponseRecorder {
		return w.answerOf(token, route.method, route.path, strings.ReplaceAll(route.body, "%d", fmt.Sprint(i)))
	}
	before := relay.Statements()
	if healthy := send(0); healthy.Code >= 300 {
		t.Fatalf("healthy: %d %s", healthy.Code, healthy.Body)
	}
	statements := relay.Statements() - before
	for k := int64(1); k <= statements; k++ {
		had := state()
		relay.CutAt(k)
		got := send(k)
		cut := relay.Cut()
		relay.Heal()
		if cut && got.Code >= 300 {
			heldToWhatWasSaved(t, k, route.method, got, state() != had)
		}
	}
}

func heldToWhatWasSaved(t *testing.T, k int64, method string, got *httptest.ResponseRecorder, saved bool) {
	t.Helper()
	again := refusedUnstarted(got)
	if again && saved {
		t.Errorf("cut at %d: told to try again after it saved: %s", k, got.Body)
	}
	if !again && !saysWhatABreakMay(method, got) {
		t.Errorf("cut at %d: %d %s", k, got.Code, got.Body)
	}
	if k == 1 && !again {
		t.Errorf("cut before anything ran: %d %s", got.Code, got.Body)
	}
}

// EXC-1447: a write is cut at each statement. Where it says "send it again", nothing of it was saved;
// the first cut, before anything was looked up, always says so.
func TestAWriteRefusedBeforeItBeganSaysTryAgain(t *testing.T) {
	w, relay, db := besideTheRelay(t)
	owner := w.signUp("unstarted-owner")
	org, token := w.createOrg(owner, "unstarted-org"), owner.session
	steadyCounts(t, w, w.deps())
	for _, route := range []cutWrite{
		{"rename org", http.MethodPatch, "/api/orgs/" + org, `{"name":"renamed%d"}`, `SELECT name FROM orgs WHERE id = '` + org + `'`},
		{"invite", http.MethodPost, "/api/orgs/" + org + "/members/", `{"email":"guest%d@example.test","role":"developer"}`, `SELECT count(*)::text FROM pending_invites`},
	} {
		t.Run(route.name, func(t *testing.T) { refusedAfterEachCut(t, w, relay, db, token, route) })
	}
}
