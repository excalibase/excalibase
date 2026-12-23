package advisors

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1140: a rule that matches every row is listed for every role, however it is written. The server keeps
// accepting it: the check only says so.

func TestMatchesEveryRow(t *testing.T) {
	for body, want := range map[string]bool{
		``:                                  true,
		`null`:                              true,
		`{}`:                                true,
		`{"_and":[]}`:                       true,
		`{"_and":[{},{"_and":[]}]}`:         true,
		`{"_or":[{"a":{"_eq":1}},{}]}`:      true,
		`{"a":{"_nin":[]}}`:                 true,
		`{"_and":[{"a":{"_nin":[]}}]}`:      true,
		`{"X-Excalibase-Role":{"_nin":[]}}`: true,
		`{"_not":{"a":{"_in":[]}}}`:         true,
		`{"_not":{"_or":[]}}`:               true,
		`{"a":{"_like":"%"}}`:               true,
		`{"_or":[{"a":{"_like":"%"}},{}]}`:  true,
		`{"_not":{"a":{"_nlike":"%%"}}}`:    true,
		`{"a":{"_nin":[]},"_and":[]}`:       true,

		`{"_or":[]}`:                                    false,
		`{"_not":{}}`:                                   false,
		`{"a":{"_eq":1}}`:                               false,
		`{"a":{"_in":[]}}`:                              false,
		`{"a":{"_nin":[1]}}`:                            false,
		`{"a":{"_nin":"X-Excalibase-Ids"}}`:             false,
		`{"a":{"_nin":[],"_eq":1}}`:                     false,
		`{"a":{"_like":"a%"}}`:                          false,
		`{"_and":[{},{"a":{"_eq":1}}]}`:                 false,
		`{"author":{}}`:                                 false,
		`{"_exists":{"_table":"public.t","_where":{}}}`: false,
		`[]`: false,
	} {
		if got := everyRowFor("user", raw(body)) >= reachValued; got != want {
			t.Errorf("everyRowFor(%s) = %v, want %v", body, got, want)
		}
	}
}

func everyRow(entry domain.TablePermissions) []Finding {
	return onlyCheck(permissionFindings(&domain.PermissionDocument{Tables: []domain.TablePermissions{entry}}), CheckEveryRow)
}

func TestEveryRowRulesOfSignedInRolesAreListed(t *testing.T) {
	got := everyRow(domain.TablePermissions{Table: "public.notes", Role: "user",
		Select: raw(`{"filter":{"_and":[]},"columns":"*"}`),
		Insert: raw(`{"check":{},"columns":"*"}`),
		Update: raw(`{"filter":{"id":{"_nin":[]}},"check":{},"columns":"*"}`),
		Delete: raw(`{"filter":{}}`)})
	levels := map[string]string{}
	for _, f := range got {
		if f.Category != CategorySecurity || f.Object != "public.notes" || f.Role != "user" || !strings.Contains(f.Message, "every row") || f.FixHint == "" {
			t.Fatalf("finding = %+v", f)
		}
		levels[f.Operation] = f.Level
	}
	want := map[string]string{"select": LevelInfo, "insert": LevelInfo, "update": LevelWarning, "delete": LevelWarning}
	if len(got) != 4 || levels["select"] != want["select"] || levels["insert"] != want["insert"] || levels["update"] != want["update"] || levels["delete"] != want["delete"] {
		t.Fatalf("levels = %v", levels)
	}
}

// An update or delete reaches only rows the select filter reaches, and none without a select permission.
func TestEveryRowWritesBoundedBySelectAreNotListed(t *testing.T) {
	bounded := everyRow(domain.TablePermissions{Table: "public.notes", Role: "user",
		Select: raw(`{"filter":{"owner_id":{"_eq":"X-Excalibase-User-Id"}},"columns":"*"}`),
		Update: raw(`{"filter":{},"check":{},"columns":"*"}`), Delete: raw(`{"filter":{}}`)})
	unread := everyRow(domain.TablePermissions{Table: "public.notes", Role: "user", Delete: raw(`{"filter":{}}`)})
	if len(bounded) != 0 || len(unread) != 0 {
		t.Fatalf("bounded = %+v, unread = %+v", bounded, unread)
	}
}

// anon has its own check, which now reads the disguised forms too; a rule is not listed twice.
func TestEveryRowAnonIsReportedOnceByItsOwnCheck(t *testing.T) {
	doc := &domain.PermissionDocument{Tables: []domain.TablePermissions{
		{Table: "public.notes", Role: "anon", Select: raw(`{"filter":{"id":{"_nin":[]}},"columns":"*"}`)},
	}}
	got := permissionFindings(doc)
	if len(got) != 1 || got[0].Check != CheckAnonUnfiltered {
		t.Fatalf("findings = %+v", got)
	}
}

// The engine always sets the role and the project id, and the user id of a signed-in caller; anon never has one
// (Principal.sessionVariables). A session check that is always true for the rule's role matches every row.
func TestSessionChecksThatAreAlwaysTrueForTheRole(t *testing.T) {
	cases := []struct {
		role, body string
		want       reach
	}{
		{"user", `{"X-Excalibase-User-Id":{"_is_null":false}}`, reachAll},
		{"anon", `{"X-Excalibase-User-Id":{"_is_null":false}}`, reachNone},
		{"anon", `{"x-excalibase-user-id":{"_is_null":true}}`, reachAll},
		{"user", `{"X-Excalibase-User-Id":{"_is_null":true}}`, reachNone},
		{"user", `{"X-Excalibase-Role":{"_eq":"user"}}`, reachAll},
		{"user", `{"X-Excalibase-Role":{"_in":["editor","user"]}}`, reachAll},
		{"user", `{"X-Excalibase-Role":{"_neq":"admin"}}`, reachAll},
		{"user", `{"X-Excalibase-Role":{"_nin":["admin"]}}`, reachAll},
		{"user", `{"X-Excalibase-Role":{"_is_null":false}}`, reachAll},
		{"user", `{"X-Excalibase-Role":{"_eq":"editor"}}`, reachNone},
		{"editor", `{"X-Excalibase-Role":{"_eq":"user"}}`, reachNone},
		{"anon", `{"X-Excalibase-Project-Id":{"_is_null":false}}`, reachAll},
		{"user", `{"X-Excalibase-Org":{"_is_null":false}}`, reachSome},
		{"user", `{"X-Excalibase-User-Id":{"_eq":"u-1"}}`, reachSome},
		{"user", `{"owner_id":{"_eq":"X-Excalibase-User-Id"}}`, reachSome},
	}
	for _, c := range cases {
		if got := everyRowFor(c.role, raw(c.body)); got != c.want {
			t.Errorf("%s %s = %v, want %v", c.role, c.body, got, c.want)
		}
	}
}

// A preset from the session ties each new row to its caller, so an empty check is no finding.
func TestInsertWithASessionPresetIsNotListed(t *testing.T) {
	for _, role := range []string{"user", "anon"} {
		doc := &domain.PermissionDocument{Tables: []domain.TablePermissions{
			{Table: "public.notes", Role: role, Insert: raw(`{"check":{},"columns":"*","set":{"owner_id":"x-excalibase-user-id"}}`)},
		}}
		for _, f := range permissionFindings(doc) {
			if f.Check == CheckEveryRow || f.Check == CheckAnonUnfiltered {
				t.Fatalf("%s: %+v", role, f)
			}
		}
	}
	// A fixed value or the role says nothing about whose row it is.
	got := everyRow(domain.TablePermissions{Table: "public.notes", Role: "user",
		Insert: raw(`{"check":{},"columns":["title"],"set":{"kind":"note","made_as":"X-Excalibase-Role"}}`)})
	if len(got) != 1 || !strings.Contains(got[0].Message, "title") || strings.Contains(got[0].FixHint, "filter") || !strings.Contains(got[0].FixHint, "check") {
		t.Fatalf("findings = %+v", got)
	}
}

func TestAPatternOfOnlyPercentSaysItSkipsNull(t *testing.T) {
	got := everyRow(domain.TablePermissions{Table: "public.notes", Role: "user", Select: raw(`{"filter":{"title":{"_like":"%"}},"columns":"*"}`)})
	if len(got) != 1 || !strings.Contains(got[0].Message, "NULL") {
		t.Fatalf("findings = %+v", got)
	}
}
