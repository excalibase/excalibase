package duework

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Two steps are done in this very run, then the end breaks: both are taken back, not only what an earlier run had done.
func TestWhatThisRunHasDoneIsTakenBackWhenTheEndBreaks(t *testing.T) {
	var undone []string
	step := func(name string) Step {
		return Step{Name: name, Undo: func(context.Context, *routeJob) error { undone = append(undone, name); return nil }}
	}
	route := Route{Name: "create", Tries: 1, Steps: []Step{step("a"), step("b")}, Ended: func(_ context.Context, _ *sql.Tx, _ *routeJob, takenBack bool) error {
		if !takenBack {
			panic("broke")
		}
		return nil
	}}
	f := newJob(route)
	r := oneRoute(f, route)
	for range 2 {
		if err := goOn(t, r, f); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(undone, " "); !f.over || got != "b a" {
		t.Errorf("over=%v, taken back: %q", f.over, got)
	}
}

// The log line of a failure is one line, and no login or signed link stands in it.
func TestTheLogLineOfAFailureCarriesNoLogin(t *testing.T) {
	route := Route{Name: "delete", Steps: []Step{{Name: "a", Do: says(errors.New("postgres://app:h1dden@db/x refused\nsecond line"))}}}
	f := newJob(route)
	r := oneRoute(f, route)
	r.Ours = []func(context.Context) error{func(context.Context) error { return errors.New("GET https://store/b?X-Amz-Signature=h1dden") }}
	var written bytes.Buffer
	before := log.Writer()
	log.SetOutput(&written)
	r.Handle(context.Background(), storage.DueWork{ProjectID: "p", Job: &f.job})
	log.SetOutput(before)
	_, line, found := strings.Cut(written.String(), "route delete of p: ")
	line, _, _ = strings.Cut(line, "\n")
	if !found || !strings.Contains(line, "second line") || strings.Contains(written.String()+f.note, "h1dden") {
		t.Errorf("log %q, note %q", written.String(), f.note)
	}
}
