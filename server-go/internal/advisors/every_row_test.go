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
		if got := matchesEveryRow(raw(body)); got != want {
			t.Errorf("matchesEveryRow(%s) = %v, want %v", body, got, want)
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
