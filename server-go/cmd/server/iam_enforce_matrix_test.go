package main

import (
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/iam/decision"
	"net/http"
	"sort"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/iam/enforce"
	"github.com/excalibase/provisioning-poc/internal/iam/shadow"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// matrixCell is one route and one caller of the policy matrix.
type matrixCell struct {
	key  routepolicy.Key
	row  routepolicy.Row
	who  int
	path string
}

// knownEnforcedDifferences are the rows where the decision and the live gates honestly differ in the status of a
// refusal that both give, each with why. The gate's status wins on them, which is the decision's, and the
// cell is refused either way: no row here lets anything through that the gates below refuse.
var knownEnforcedDifferences = map[string]string{
	"POST /api/projects/{projectId}/databases": "the matrix names a database key, which the route refuses with 403 or 409 after its role check " +
		"because adding a database wants the container id; the decision answers 404 for a database id there, as it does for no id.",
}

// differenceIsKnown is a refusal on the live gates that the decision answers with another refusal on a known row.
func (c matrixCell) differenceIsKnown(plainCode, code int) bool {
	_, known := knownEnforcedDifferences[c.key.String()]
	return known && !isAnswer(code) && plainCode >= http.StatusBadRequest
}

func (c matrixCell) name(principals []principal) string {
	return c.key.String() + " as " + principals[c.who].Name
}

// matrixCells are the cells the table asserts, in a fixed order.
func matrixCells(t *testing.T, principals []principal) []matrixCell {
	t.Helper()
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatal(err)
	}
	var cells []matrixCell
	for key, row := range index {
		for who, p := range principals {
			if routepolicy.Expect(row, key.Method, p.Principal) != routepolicy.Unasserted {
				cells = append(cells, matrixCell{key: key, row: row, who: who, path: concreteRequestPath(key.Pattern)})
			}
		}
	}
	sort.Slice(cells, func(i, j int) bool {
		if cells[i].key != cells[j].key {
			return cells[i].key.String() < cells[j].key.String()
		}
		return cells[i].who < cells[j].who
	})
	if len(cells) < 1000 {
		t.Fatalf("only %d cells; the matrix did not load", len(cells))
	}
	return cells
}

// provenDecision is what the shadow check made of a request: the status the decision refused with, or 0 when it
// allowed or the request was not compared.
func provenDecision(results []shadow.Result) (refusal int, compared bool) {
	for _, result := range results {
		if result.Kind == shadow.KindCompared {
			return result.Decision, true
		}
	}
	return 0, false
}

// refusedOrNotReached is a gate that refused with the status, or a request an earlier gate (a deploy token's, a
// metrics key's, a platform service token's) already refused with it, which never reached this one.
func refusedOrNotReached(outcomes []enforce.Outcome, status int) bool {
	if len(outcomes) == 0 {
		return true
	}
	if len(outcomes) != 1 {
		return false
	}
	// A route whose org is in the body is left to its handler, which must then refuse as the decision does.
	deferredToHandler := outcomes[0].Verdict == enforce.Deferred && outcomes[0].Reason == decision.ReasonHandlerChecks
	return deferredToHandler || outcomes[0].Verdict == enforce.Refused && outcomes[0].Status == status
}

func isAnswer(code int) bool {
	return code != http.StatusUnauthorized && code != http.StatusForbidden && code != http.StatusNotFound
}

// With the flag off the gate is next: every cell answers as it does without the gate, and nothing is read.
func TestIAMEnforcement_FlagOffChangesNoAnswerAndReadsNothing(t *testing.T) {
	silenceRecovererStacks(t)
	plain, plainPrincipals := policyRouter(t)
	source := newEnforceSource()
	gated, principals, sink := enforcedMatrix(t, source, iamOff())
	for _, c := range matrixCells(t, principals) {
		wantCode, wantBody := plain.request(c.key.Method, c.path, plainPrincipals[c.who].token)
		code, body := gated.request(c.key.Method, c.path, principals[c.who].token)
		if code != wantCode || (!differsPerRouter[c.path] && stable(body) != stable(wantBody)) {
			t.Errorf("%s: with the gate %d %q, without %d %q", c.name(principals), code, body, wantCode, wantBody)
		}
	}
	if reads := source.reads.Load(); reads != 0 {
		t.Errorf("the gate read the store %d times while the flag was off", reads)
	}
	if outcomes := sink.take(); len(outcomes) != 0 {
		t.Errorf("the gate judged %d requests while the flag was off", len(outcomes))
	}
}

// cellAnswers is everything one cell of the flag-on matrix produced: what the gates answer without the gate,
// what the shadow check proved the decision to be, and what the router with the gate answered.
type cellAnswers struct {
	plainCode, code    int
	plainBody, body    string
	refusal            int
	compared           bool
	outcomes           []enforce.Outcome
	cell               matrixCell
	differsPerRouterOK bool
}

// problems are what is wrong with the cell, if anything.
func (a cellAnswers) problems() []string {
	found := a.decisionProblems()
	if !isAnswer(a.plainCode) && isAnswer(a.code) {
		found = append(found, fmt.Sprintf("refused without the gate (%d), answered with it (%d)", a.plainCode, a.code))
	}
	if a.plainCode != a.code && !a.cell.differenceIsKnown(a.plainCode, a.code) {
		found = append(found, fmt.Sprintf("%d without the gate, %d with it, and the row is not a known difference", a.plainCode, a.code))
	}
	return found
}

// decisionProblems: where the decision refuses, the gate answers with its status; where it allows, or was not
// compared, the answer is exactly what the gates and the handler give without the gate.
func (a cellAnswers) decisionProblems() []string {
	if a.compared && a.refusal != 0 {
		if a.code != a.refusal || !refusedOrNotReached(a.outcomes, a.refusal) {
			return []string{fmt.Sprintf("the decision refuses with %d; the gate answered %d, outcomes %+v", a.refusal, a.code, a.outcomes)}
		}
		return nil
	}
	var found []string
	if len(a.outcomes) > 1 || len(a.outcomes) == 1 && a.outcomes[0].Verdict == enforce.Refused {
		found = append(found, fmt.Sprintf("the decision allows or was not compared, and the gate refused: %+v", a.outcomes))
	}
	if a.code != a.plainCode || (!a.differsPerRouterOK && stable(a.body) != stable(a.plainBody)) {
		found = append(found, fmt.Sprintf("with the gate %d %q, without %d %q", a.code, a.body, a.plainCode, a.plainBody))
	}
	return found
}

// With the flag on, every cell is answered as the decision the shadow check proved: a refusal with the
// decision's status where it refuses, and exactly what the gates and the handler answer without the gate
// where it allows. The gate refuses nothing the decision allows, and nothing it allows gets past a refusing gate.
func TestIAMEnforcement_FlagOnAnswersTheProvenDecisionOnEveryCell(t *testing.T) {
	silenceRecovererStacks(t)
	plain, plainPrincipals := policyRouter(t)
	shadowed, shadowPrincipals, check, results := shadowedMatrix(t, &matrixIAM{})
	enforced, principals, sink := enforcedMatrix(t, newEnforceSource(), iamOn())
	refusedByGate, passed := 0, 0
	for _, c := range matrixCells(t, principals) {
		answers := cellAnswers{cell: c, differsPerRouterOK: differsPerRouter[c.path]}
		answers.plainCode, answers.plainBody = plain.request(c.key.Method, c.path, plainPrincipals[c.who].token)
		shadowed.request(c.key.Method, c.path, shadowPrincipals[c.who].token)
		check.Idle()
		answers.refusal, answers.compared = provenDecision(results.take())
		answers.code, answers.body = enforced.request(c.key.Method, c.path, principals[c.who].token)
		answers.outcomes = sink.take()
		for _, problem := range answers.problems() {
			t.Errorf("%s: %s", c.name(principals), problem)
		}
		if answers.compared && answers.refusal != 0 {
			refusedByGate++
		} else {
			passed++
		}
	}
	t.Logf("%d cells refused by the gate with the decision's status, %d passed to the gates below", refusedByGate, passed)
	if refusedByGate < 100 || passed < 100 {
		t.Errorf("the gate refused %d and passed %d cells; the matrix did not drive it", refusedByGate, passed)
	}
}
