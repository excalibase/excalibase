package main

import (
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/iam/decision"
	"net/http"
	"sort"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/iam/enforce"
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
