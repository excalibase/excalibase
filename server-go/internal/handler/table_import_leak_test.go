package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/tableimport"
	"github.com/excalibase/provisioning-poc/internal/testutil/locktest"
)

// cellMarker stands for a customer's cell, wherever a database error can carry one.
const cellMarker = "cell-4111-marker"

// importCapturedLog collects what the platform logs while the test runs.
func importCapturedLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &out
}

// keptOfImport is what the platform holds of one import: its log, its record and its audit entry.
func keptOfImport(t *testing.T, f *importFixture, logged *bytes.Buffer) map[string]string {
	t.Helper()
	runs, err := f.handler.Runs().Recent(context.Background(), importProject, 1)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs %v %v", runs, err)
	}
	record, _ := json.Marshal(runs[0])
	return map[string]string{"the log": logged.String(), "the record": string(record), "the audit entry": f.audit.entries[0].Details}
}

func assertNothingKeptTheCell(t *testing.T, f *importFixture, logged *bytes.Buffer) {
	t.Helper()
	for where, text := range keptOfImport(t, f, logged) {
		if strings.Contains(text, cellMarker) {
			t.Errorf("%s holds the cell: %s", where, text)
		}
	}
}

func TestImport_NoCellOfADatabaseErrorIsLoggedOrKept(t *testing.T) {
	trigger := "PL/pgSQL function check_row() line 3 at RAISE\nCOPY imp, line 2"
	plain := `COPY imp, line 2, column a: "` + cellMarker + `"`
	// answered says the caller reads the database's own words, as their own rows.
	cases := map[string]struct {
		code, where string
		answered    bool
	}{
		"a trigger's exception": {"P0001", trigger, false},
		"an internal error":     {"XX000", plain, false},
		"a resource error":      {"54000", plain, false},
		"not allowed":           {"42501", trigger, true},
		"a bad value":           {"22P02", plain, true},
		"a missing value":       {"23502", plain, true},
		"a duplicate":           {"23505", plain, true},
		"a trigger's check":     {"23514", trigger, true},
		"a rule of its own":     {"23999", trigger, true},
		"no schema":             {"3F000", plain, false},
		"a timeout":             {"57014", plain, false},
		"a full disk":           {"53100", plain, false},
		"a table that exists":   {"42P07", plain, false},
		"a table that is gone":  {"42P01", plain, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newImportFixture(t)
			refusal := &pq.Error{Code: pq.ErrorCode(tc.code), Message: "bad " + cellMarker, Detail: cellMarker, Hint: cellMarker, Where: tc.where}
			if tc.where == trigger {
				refusal.Constraint, refusal.Column = cellMarker, cellMarker
			}
			f.target.loadErr = tableimport.FromDatabase(refusal, []int{2, 3})
			logged := importCapturedLog(t)
			rec := f.do(importRequest(t, validImportOptions, "a,b\n1,2\n"))
			if got := strings.Contains(rec.Body.String(), cellMarker); got != tc.answered {
				t.Errorf("the answer: %d %s", rec.Code, rec.Body)
			}
			assertNothingKeptTheCell(t, f, logged)
			if rec.Code == http.StatusInternalServerError && !strings.Contains(logged.String(), "SQLSTATE "+tc.code) {
				t.Errorf("the log does not say the SQLSTATE: %s", logged)
			}
		})
	}
}

// A cell the server itself refuses is echoed to its caller only.
func TestImport_NoCellOfARefusedValueIsLoggedOrKept(t *testing.T) {
	f := newImportFixture(t)
	f.target.loadErr = &tableimport.RowErrors{Errors: []tableimport.RowError{{Line: 2, Column: "a", Value: cellMarker, Message: "integer: not a whole number"}}}
	logged := importCapturedLog(t)
	f.do(importRequest(t, validImportOptions, "a,b\n1,2\n"))
	assertNothingKeptTheCell(t, f, logged)
}

// The lock the other servers see is held for the whole run, not for the request.
func TestImport_TheSharedLockIsHeldUntilTheRunEnds(t *testing.T) {
	f, slow, _ := slowFixture(t)
	locks := locktest.NewSource()
	f.handler.SetProjectLock(locks.Lock)
	if rec := f.do(asyncImport(t)); rec.Code != http.StatusAccepted {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	_, got, err := locks.Lock(importLockKey(importProject)).Acquire(context.Background())
	if err != nil || got || locks.Holders() != 1 {
		t.Fatalf("another server could start: got=%v holders=%d %v", got, locks.Holders(), err)
	}
	close(slow.gate)
	f.handler.Runs().Wait(context.Background())
	if locks.Holders() != 0 {
		t.Fatalf("%d locks left held", locks.Holders())
	}
}
