package iam

import (
	"strings"
	"testing"
)

func TestDocumentIsParsedStrictly(t *testing.T) {
	stmt := `{"effect":"allow","actions":["app:Get"],"resources":["*"]}`
	cases := map[string]struct{ doc, want string }{
		"unknown top field":   {`{"version":1,"statements":[` + stmt + `],"extra":1}`, "extra"},
		"unknown stmt field":  {`{"version":1,"statements":[{"effect":"allow","actions":["app:Get"],"resources":["*"],"sid":"x"}]}`, "statements[0]"},
		"duplicate key":       {`{"version":1,"version":1,"statements":[` + stmt + `]}`, "duplicate"},
		"duplicate stmt key":  {`{"version":1,"statements":[` + stmt + `,{"effect":"allow","effect":"deny","actions":["app:Get"],"resources":["*"]}]}`, "statements[1]"},
		"wrong case top":      {`{"Version":1,"statements":[` + stmt + `]}`, "Version"},
		"wrong case stmt":     {`{"version":1,"statements":[{"Effect":"allow","actions":["app:Get"],"resources":["*"]}]}`, "statements[0]"},
		"trailing data":       {`{"version":1,"statements":[` + stmt + `]} {}`, "trailing"},
		"trailing garbage":    {`{"version":1,"statements":[` + stmt + `]}x`, ""},
		"empty statements":    {`{"version":1,"statements":[]}`, "statements"},
		"missing statements":  {`{"version":1}`, "statements"},
		"missing version":     {`{"statements":[` + stmt + `]}`, "version"},
		"unknown version":     {`{"version":2,"statements":[` + stmt + `]}`, "version"},
		"version as string":   {`{"version":"1","statements":[` + stmt + `]}`, "version"},
		"version as float":    {`{"version":1.0,"statements":[` + stmt + `]}`, "version"},
		"null actions":        {`{"version":1,"statements":[{"effect":"allow","actions":null,"resources":["*"]}]}`, "statements[0]"},
		"empty actions":       {`{"version":1,"statements":[{"effect":"allow","actions":[],"resources":["*"]}]}`, "statements[0]"},
		"empty resources":     {`{"version":1,"statements":[` + stmt + `,{"effect":"deny","actions":["app:Get"],"resources":[]}]}`, "statements[1]"},
		"unknown effect":      {`{"version":1,"statements":[{"effect":"Allow","actions":["app:Get"],"resources":["*"]}]}`, "effect"},
		"empty effect":        {`{"version":1,"statements":[{"effect":"","actions":["app:Get"],"resources":["*"]}]}`, "effect"},
		"unknown action":      {`{"version":1,"statements":[{"effect":"allow","actions":["app:Nope"],"resources":["*"]}]}`, "app:Nope"},
		"wrong case action":   {`{"version":1,"statements":[{"effect":"allow","actions":["app:get"],"resources":["*"]}]}`, "app:get"},
		"unknown service":     {`{"version":1,"statements":[{"effect":"allow","actions":["nope:*"],"resources":["*"]}]}`, "nope:*"},
		"action not a string": {`{"version":1,"statements":[{"effect":"allow","actions":[1],"resources":["*"]}]}`, "statements[0]"},
		"bad resource":        {`{"version":1,"statements":[{"effect":"allow","actions":["app:Get"],"resources":["project/*/app"]}]}`, "statements[0]"},
		"not an object":       {`[]`, ""},
		"empty input":         {``, ""},
		"null":                {`null`, ""},
	}
	for name, tc := range cases {
		_, err := ParseDocument([]byte(tc.doc))
		if err == nil {
			t.Errorf("%s: accepted %s", name, tc.doc)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %q does not name %q", name, err, tc.want)
		}
	}
}

func TestDocumentLimitsAreCheckedBeforeParsing(t *testing.T) {
	stmt := `{"effect":"allow","actions":["app:Get"],"resources":["*"]}`
	many := `{"version":1,"statements":[` + strings.Repeat(stmt+",", MaxStatements) + stmt + `]}`
	if _, err := ParseDocument([]byte(many)); err == nil || !strings.Contains(err.Error(), "statements") {
		t.Errorf("%d statements accepted: %v", MaxStatements+1, err)
	}
	exactly := `{"version":1,"statements":[` + strings.Repeat(stmt+",", MaxStatements-1) + stmt + `]}`
	if _, err := ParseDocument([]byte(exactly)); err != nil {
		t.Errorf("%d statements refused: %v", MaxStatements, err)
	}
	// Not even valid JSON: the size is refused before the bytes are read.
	oversize := strings.Repeat("{", MaxDocumentBytes+1)
	_, err := ParseDocument([]byte(oversize))
	if err == nil || !strings.Contains(err.Error(), "bytes") {
		t.Errorf("oversize document: %v", err)
	}
}

func TestDocumentSurvivesARoundTrip(t *testing.T) {
	doc, err := ParseDocument([]byte(`{"statements":[{"resources":["project/prj-a/*","org"],"actions":["app:Deploy","database:*"],"effect":"deny"}],"version":1}`))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := doc.Encode()
	if err != nil {
		t.Fatal(err)
	}
	again, err := ParseDocument(encoded)
	if err != nil {
		t.Fatalf("re-parse %s: %v", encoded, err)
	}
	if again.Statements[0].Effect != Deny || len(again.Statements[0].Actions) != 2 || again.Version != 1 {
		t.Errorf("round trip changed the document: %+v", again)
	}
}

func TestPlatformActionsAreRejectedAndNeverMatchedByStar(t *testing.T) {
	for _, action := range []string{"platform:ManageVault", "platform:*", "platform:Nope"} {
		doc := `{"version":1,"statements":[{"effect":"allow","actions":["` + action + `"],"resources":["*"]}]}`
		if _, err := ParseDocument([]byte(doc)); err == nil || !strings.Contains(err.Error(), "platform") {
			t.Errorf("%s accepted in a document: %v", action, err)
		}
	}
	everything := wide(mustPolicy(t, "pol-all", allowEverything))
	serviceWide := wide(mustPolicy(t, "pol-svc", `{"version":1,"statements":[{"effect":"allow","actions":["org:*","iam:*"],"resources":["*"]}]}`))
	for _, grants := range [][]Grant{everything, serviceWide} {
		if allowed(grants, "platform:ManageVault", "org") {
			t.Error("a wildcard matched a platform action")
		}
	}
	if !allowed(everything, "org:Get", "org") {
		t.Error("the star no longer matches an ordinary action")
	}
}

func TestActionPatternsMatchExactServiceOrAll(t *testing.T) {
	policy := mustPolicy(t, "pol-1", `{"version":1,"statements":[{"effect":"allow","actions":["app:Deploy","site:*"],"resources":["*"]}]}`)
	grants := wide(policy)
	cases := map[string]bool{"app:Deploy": true, "app:Get": false, "site:Get": true, "site:Deploy": true, "function:Deploy": false}
	for action, want := range cases {
		if got := allowed(grants, authzAction(action), "project/prj-a"); got != want {
			t.Errorf("%s: got %v, want %v", action, got, want)
		}
	}
}
