package mcpserver

import (
	"net/http"
	"strings"
	"testing"
)

const (
	gqlWrite = `{"query":"mutation { createTodos(input: {title: \"x\"}) { id } }"}`
	gqlRead  = `{"query":"{ todos { id } }"}`
)

// heldPreferences ask for a write to be held back: a trial, a cap, or one of the two written so it cannot be read.
var heldPreferences = []string{
	"tx=rollback", "TX=rollback", "tx =\trollback", `tx="rollback"`, `tx="roll\back"`, "  tx=rollback  ",
	"return=minimal, tx=rollback", "tx=rollback, return=minimal", "count=exact,tx=rollback,return=minimal",
	"tx=commit, tx=rollback", "tx=rollback, tx=commit", "tx=rollback; a=b", ",,tx=rollback", `a="x\",y", tx=rollback`,
	`a=b"c, tx=rollback`, `a=b="x, tx=rollback`,
	"max-affected=1", "Max-Affected = 0", `max-affected="5"`, "handling=strict, max-affected=1", "max-affected=abc",
	"tx", "tx=", "tx=Rollback", "tx=banana", "'tx=rollback'", `"tx"=rollback`, "a=1; tx=rollback", "a=1; max-affected=1",
	`a="never closed, tx=rollback`, "return=representation tx=rollback", "return=representation\tmax-affected = 1",
	"handling tx=rollback", "tx rollback",
}

var otherPreferences = []string{
	"", "tx=commit", `TX = "commit"`, "return=representation", "count=exact, return=minimal", "resolution=merge-duplicates",
	"max-affected=", `note="tx=rollback"`, `note="a, max-affected=1"`, "a=b==", "a=two words", `a="b=c d"`, "tx:rollback",
}

func graphQLProbe(body, prefer string) probeArgs {
	return probeArgs{API: "graphql", Body: body, Prefer: prefer}
}

func TestAGraphQLMutationThatAsksToBeHeldBackIsRefused(t *testing.T) {
	for _, prefer := range heldPreferences {
		_, err := probeTarget(false, testProjectA, graphQLProbe(gqlWrite, prefer))
		if err == nil || !strings.Contains(err.Error(), "use api=rest") {
			t.Errorf("prefer %q: err = %v", prefer, err)
		}
	}
}

func TestEveryOtherGraphQLProbeGoesOnAsBefore(t *testing.T) {
	for _, prefer := range otherPreferences {
		if _, err := probeTarget(false, testProjectA, graphQLProbe(gqlWrite, prefer)); err != nil {
			t.Errorf("mutation, prefer %q: %v", prefer, err)
		}
	}
	for _, prefer := range append(heldPreferences, otherPreferences...) {
		for _, readOnly := range []bool{false, true} {
			if _, err := probeTarget(readOnly, testProjectA, graphQLProbe(gqlRead, prefer)); err != nil {
				t.Errorf("query, read-only %v, prefer %q: %v", readOnly, prefer, err)
			}
		}
	}
}

// The SQL engines run the first operation whatever operationName says, so a document that holds a mutation is refused
// whichever one is named. A comment or string naming it is refused too, as on a read-only connection.
func TestAHeldBackDocumentThatNamesAMutationAnywhereIsRefused(t *testing.T) {
	for name, body := range map[string]string{
		"the query named, mutation first": `{"query":"mutation M { deleteTodos(where: {}) { id } } query Q { todos { id } }","operationName":"Q"}`,
		"the query named, query first":    `{"query":"query Q { todos { id } } mutation M { deleteTodos(where: {}) { id } }","operationName":"Q"}`,
		"the mutation named":              `{"query":"query Q { todos { id } } mutation M { deleteTodos(where: {}) { id } }","operationName":"M"}`,
		"after a comment":                 `{"query":"# try\nmutation { deleteTodos(where: {}) { id } }"}`,
		"written with an escape":          `{"query":"\u006dutation { deleteTodos(where: {}) { id } }"}`,
		"only in a comment":               `{"query":"# no mutation here\n{ todos { id } }"}`,
		"only in a string":                `{"query":"{ todos(where: {title: {eq: \"mutation\"}}) { id } }"}`,
	} {
		if _, err := probeTarget(false, testProjectA, graphQLProbe(body, "tx=rollback")); err == nil {
			t.Errorf("%s was not refused", name)
		}
		if _, err := probeTarget(false, testProjectA, graphQLProbe(body, "")); err != nil {
			t.Errorf("%s without prefer: %v", name, err)
		}
	}
}

func TestTheOtherRefusalsKeepTheirOwnAnswer(t *testing.T) {
	for name, want := range map[string]struct {
		readOnly bool
		body     string
		says     string
	}{
		"a read-only connection":    {true, gqlWrite, "read-only"},
		"a body that is not JSON":   {false, `mutation`, "body must be JSON"},
		"a body without a document": {false, `{"mutation":"x"}`, "body must be one"},
		"an empty body":             {false, "", "body must be one"},
		"a huge body":               {false, `{"query":"mutation ` + strings.Repeat("x", maxProbeRequestBody) + `"}`, "body must be JSON"},
	} {
		_, err := probeTarget(want.readOnly, testProjectA, graphQLProbe(want.body, "tx=rollback"))
		if err == nil || !strings.Contains(err.Error(), want.says) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	long := strings.Repeat("a,", maxProbeHeader) + "tx=rollback"
	if _, err := probeTarget(false, testProjectA, graphQLProbe(gqlWrite, long)); err == nil || !strings.Contains(err.Error(), "prefer must be") {
		t.Errorf("a huge prefer: err = %v", err)
	}
}

func TestARefusedMutationSendsNothingForAnyCaller(t *testing.T) {
	plane := okPlane()
	cs, routes := probeSession(t, plane, writeCaller())
	for name, credential := range map[string]map[string]any{
		"anonymous":         {},
		"a publishable key": {"publishable_key": testPublishableKey},
		"a signed-in user":  {"access_token": fakeJWT(`{"projectId":"` + testProjectA + `","role":"user"}`)},
	} {
		args := map[string]any{"project_id": testProjectA, "api": "graphql", "body": gqlWrite, "prefer": "tx=rollback",
			"origin": "https://todo.example.test"}
		for key, value := range credential {
			args[key] = value
		}
		for attempt := 1; attempt <= 2; attempt++ {
			if res := callTool(t, cs, "test_api_request", args); !res.IsError || !strings.Contains(resultText(res), "use api=rest") {
				t.Errorf("%s, attempt %d: %s", name, attempt, resultText(res))
			}
		}
	}
	if len(plane.requests) != 0 || len(routes.calls) != 0 {
		t.Fatalf("sent: %d to the data plane, %d to the platform", len(plane.requests), len(routes.calls))
	}
	structured(t, callTool(t, cs, "test_api_request", map[string]any{"project_id": testProjectA, "api": "graphql", "body": gqlWrite}))
	if len(plane.requests) != 1 {
		t.Fatalf("the same mutation without the preference: %d requests", len(plane.requests))
	}
}

func TestARestTrialWriteIsSentWithItsPreference(t *testing.T) {
	plane := okPlane()
	cs, _ := probeSession(t, plane, writeCaller())
	for _, api := range []string{"", "rest"} {
		structured(t, callTool(t, cs, "test_api_request", map[string]any{"project_id": testProjectA, "api": api,
			"method": "POST", "path": "todos", "body": `{"title":"mutation"}`, "prefer": "tx=rollback, max-affected=1"}))
	}
	if len(plane.requests) != 2 {
		t.Fatalf("requests = %d", len(plane.requests))
	}
	for _, request := range plane.requests {
		if request.Method != http.MethodPost || request.Header.Get("Prefer") != "tx=rollback, max-affected=1" {
			t.Errorf("sent %s with Prefer %q", request.Method, request.Header.Get("Prefer"))
		}
	}
}
