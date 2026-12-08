package migrationcheck

import (
	"encoding/json"
	"strings"
	"testing"
)

// EXC-973: an UPDATE or DELETE that is not narrowed to a few rows holds its locks for the whole table.
func TestBulkWriteIsFlaggedWhenNothingNarrowsIt(t *testing.T) {
	for _, tc := range []struct {
		engine Engine
		sql    string
	}{
		{Postgres, "UPDATE orders SET status = 'old'"},
		{Postgres, "update orders set note = 'x' where note is null"},
		{Postgres, "UPDATE orders SET a = 1 WHERE created_at < now() - interval '1 year'"},
		{Postgres, "UPDATE orders SET a = (SELECT x FROM u WHERE u.id = 1)"},
		{Postgres, "DELETE FROM orders"},
		{Postgres, "DELETE FROM orders WHERE created_at < '2020-01-01'"},
		{MySQL, "UPDATE orders SET status = 'old'"},
		{MySQL, "DELETE FROM orders WHERE note IS NULL"},
	} {
		findings := Analyze(tc.engine, tc.sql)
		if len(findings) != 1 || findings[0].Code != CodeBulkWriteLocksRows || findings[0].Severity != SeverityLock || findings[0].Message == "" {
			t.Errorf("%s %q: got %+v", tc.engine, tc.sql, findings)
		}
	}
}

func TestANarrowOrUnrelatedStatementIsNotABulkWrite(t *testing.T) {
	for _, sql := range []string{
		"UPDATE orders SET a = 1 WHERE id = 5",
		"UPDATE orders SET a = 1 WHERE id IN (1, 2, 3)",
		"UPDATE orders SET a = 1 WHERE note IS NULL AND id = 7",
		"DELETE FROM orders WHERE id = 5",
		"DELETE FROM orders WHERE id IN (SELECT id FROM gone)",
		"SELECT * FROM orders",
		"INSERT INTO orders (a) VALUES (1)",
		"SELECT 'UPDATE orders SET a = 1'",
		"-- DELETE FROM orders\nSELECT 1",
		"CREATE TABLE updates (a int)",
	} {
		if findings := Analyze(Postgres, sql); len(findings) != 0 {
			t.Errorf("%q flagged %v", sql, codes(findings))
		}
	}
}

// With FEATURE_BACKFILL on, an UPDATE carries the request the helper takes, prefilled and not run.
func TestBulkUpdateOffersTheBackfillHelperWhenItIsOn(t *testing.T) {
	findings := AnalyzeWith(Postgres, "UPDATE orders SET note = 'x' WHERE note IS NULL;\nSELECT 1", Options{OfferBackfill: true})
	if len(findings) != 1 || findings[0].Code != CodeBulkWriteLocksRows || findings[0].Backfill == nil {
		t.Fatalf("got %+v", findings)
	}
	offer := findings[0].Backfill
	if offer.SQL != "UPDATE orders SET note = 'x' WHERE note IS NULL" || offer.BatchSize != 1000 || offer.PauseMs != 0 {
		t.Errorf("offer = %+v", offer)
	}
	raw, _ := json.Marshal(offer)
	if string(raw) != `{"sql":"UPDATE orders SET note = 'x' WHERE note IS NULL","batchSize":1000,"pauseMs":0}` {
		t.Errorf("the offer is the helper's request shape: %s", raw)
	}
	if !strings.Contains(findings[0].Message, "batched backfill") {
		t.Errorf("the message names the helper: %s", findings[0].Message)
	}
}

func TestBulkUpdateOffersNothingWhenTheHelperIsOff(t *testing.T) {
	for _, findings := range [][]Finding{
		Analyze(Postgres, "UPDATE orders SET a = 1"),
		AnalyzeWith(Postgres, "UPDATE orders SET a = 1", Options{}),
	} {
		if len(findings) != 1 || findings[0].Backfill != nil || strings.Contains(findings[0].Message, "batched backfill") {
			t.Errorf("flag off must warn plainly: %+v", findings)
		}
	}
}

func TestOnlyAnUpdateTheHelperAcceptsIsOffered(t *testing.T) {
	for _, tc := range []struct {
		engine Engine
		sql    string
		offer  bool
	}{
		{Postgres, "UPDATE orders SET a = 1", true},
		{MySQL, "UPDATE orders SET a = 1", true},
		{MySQL, "UPDATE `orders` SET `a` = 1 WHERE `a` IS NULL", true},
		{Postgres, "DELETE FROM orders", false},
		{MySQL, "DELETE FROM orders WHERE note IS NULL", false},
		{Postgres, "UPDATE orders SET a = u.a FROM u", false},
		{Postgres, "UPDATE orders SET a = 1 RETURNING id", false},
	} {
		findings := AnalyzeWith(tc.engine, tc.sql, Options{OfferBackfill: true})
		if len(findings) != 1 || (findings[0].Backfill != nil) != tc.offer {
			t.Errorf("%s %q: offer wanted %v, got %+v", tc.engine, tc.sql, tc.offer, findings)
		}
	}
}

// The offer is a request to confirm: the statement is not rewritten into a run.
func TestTheOfferRewritesNothing(t *testing.T) {
	script := "UPDATE orders SET a = 1"
	findings := AnalyzeWith(Postgres, script, Options{OfferBackfill: true})
	if findings[0].SafeSQL != "" || SafeScript(script, findings) != "" {
		t.Errorf("safe = %q", findings[0].SafeSQL)
	}
}

// A statement that already ran is not offered again: after a success the finding is the plain warning, whatever
// the batched backfill offered before it ran.
func TestForOutcome_AnAppliedStatementKeepsTheWarningAndLosesTheOffer(t *testing.T) {
	findings := AnalyzeWith(Postgres, "UPDATE accounts SET status = 'closed'", Options{OfferBackfill: true})
	if len(findings) != 1 || findings[0].Backfill == nil {
		t.Fatalf("setup: %+v", findings)
	}
	after := ForOutcome(findings, OutcomeRan)
	if len(after) != 1 || after[0].Backfill != nil || strings.Contains(after[0].Message, "batched backfill") || after[0].Message == "" {
		t.Errorf("after a success: %+v", after)
	}
	if findings[0].Backfill == nil {
		t.Error("the caller's findings were changed in place")
	}
}

// Only an error the server reported, on a script of one statement, leaves the statement not applied: that keeps the offer.
func TestForOutcome_AServerRefusalOfOneStatementKeepsTheOffer(t *testing.T) {
	for _, engine := range []Engine{Postgres, MySQL} {
		findings := AnalyzeWith(engine, "UPDATE orders SET a = 1 WHERE a IS NULL", Options{OfferBackfill: true})
		if after := ForOutcome(findings, OutcomeRefused); len(after) != 1 || after[0].Backfill == nil {
			t.Errorf("%s: after a server refusal: %+v", engine, after)
		}
	}
}

// A lost connection or a cancelled run may have landed: no offer, on either engine.
func TestForOutcome_AnUnknownOutcomeGetsNoOffer(t *testing.T) {
	for _, engine := range []Engine{Postgres, MySQL} {
		findings := AnalyzeWith(engine, "UPDATE orders SET a = 1 WHERE a IS NULL", Options{OfferBackfill: true})
		after := ForOutcome(findings, OutcomeUnknown)
		if len(after) != 1 || after[0].Backfill != nil || strings.Contains(after[0].Message, "batched backfill") {
			t.Errorf("%s: after an unknown outcome: %+v", engine, after)
		}
	}
}

// A script of several statements may be partly applied (MySQL DDL commits by itself; a Postgres script with its own
// COMMIT can too), so even a server refusal gets no offer, on either engine.
func TestForOutcome_AScriptOfSeveralStatementsGetsNoOffer(t *testing.T) {
	for engine, script := range map[Engine]string{
		MySQL:    "CREATE TABLE x (a int); UPDATE orders SET a = 1",
		Postgres: "BEGIN; UPDATE orders SET a = 1; COMMIT; UPDATE orders SET b = 2",
	} {
		findings := AnalyzeWith(engine, script, Options{OfferBackfill: true})
		for _, finding := range ForOutcome(findings, OutcomeRefused) {
			if finding.Backfill != nil || strings.Contains(finding.Message, "batched backfill") {
				t.Errorf("%s: a script that may be partly applied was offered the backfill: %+v", engine, finding)
			}
		}
	}
}

func TestSafeScriptAfter_KeepsABulkWriteOnlyAfterAServerRefusalOfOneStatement(t *testing.T) {
	one := Analyze(Postgres, "UPDATE orders SET a = 1")
	if SafeScriptAfter("UPDATE orders SET a = 1", one, OutcomeRefused) == "" && SafeScript("UPDATE orders SET a = 1", one) != "" {
		t.Error("a refused single statement lost its script")
	}
	for _, outcome := range []Outcome{OutcomeRan, OutcomeUnknown} {
		if got := SafeScriptAfter("UPDATE orders SET a = 1", one, outcome); got != "" {
			t.Errorf("outcome %d kept %q", outcome, got)
		}
	}
	several := Analyze(Postgres, "UPDATE orders SET a = 1; UPDATE orders SET b = 2")
	if got := SafeScriptAfter("UPDATE orders SET a = 1; UPDATE orders SET b = 2", several, OutcomeRefused); got != "" {
		t.Errorf("a script of two statements kept %q", got)
	}
}
