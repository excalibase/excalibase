package service

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const separateProject = "keep the documents in a separate project"

// Dropping or moving is advised only when it would be enough: never beside an edge function's table.
func TestTheAdviceAboutWhatBlocksIsOneSentenceForTheCheckAndTheRefusal(t *testing.T) {
	own, edge := "table:public.customers\n", "table:nosql.todos\n"
	for name, c := range map[string]struct {
		tables    string
		functions bool
		drop      bool
	}{
		"own tables only":            {tables: own, drop: true},
		"functions only":             {functions: true, drop: true},
		"edge table only":            {tables: edge},
		"own and edge tables":        {tables: edge + own},
		"a function and edge tables": {tables: edge, functions: true},
	} {
		t.Run(name, func(t *testing.T) {
			h := newMongoUsersHarness(t)
			h.svc.SetDocumentPermissions(fakePermissionDocs{})
			if c.functions {
				h.svc.SetDocumentPermissions(functionDocs{})
			}
			h.sqlTables(c.tables, nil)
			check, err := h.svc.DocumentLiveCheck(context.Background(), mongoProject)
			if err != nil {
				t.Fatal(err)
			}
			refused := h.switchOn("orders", ownerFields)
			requireOneAdvice(t, check.Advice, refused, c.drop)
		})
	}
}

// requireOneAdvice wants the refusal to end in the check's advice, which names dropping only when drop says so.
func requireOneAdvice(t *testing.T, advice string, refused error, drop bool) {
	t.Helper()
	if !errors.Is(refused, ErrSQLStillServed) || advice == "" || !strings.HasSuffix(refused.Error(), advice) {
		t.Fatalf("advice %q, refusal %v", advice, refused)
	}
	if !strings.Contains(advice, separateProject) || strings.Contains(advice, "Drop or move") != drop {
		t.Fatalf("advice %q", advice)
	}
	words := strings.ToLower(refused.Error())
	if !drop && (strings.Contains(words, "drop") || strings.Contains(words, "untrack")) {
		t.Fatalf("advice that cannot help: %v", refused)
	}
}

// The page read "nothing stands in the way"; the refusal is judged on what is there at the click.
func TestATableMadeBetweenTheCheckAndTheSwitchIsRefusedWithTheSameAdvice(t *testing.T) {
	h := newMongoUsersHarness(t)
	h.svc.SetDocumentPermissions(fakePermissionDocs{})
	h.sqlTables("", nil)
	check, err := h.svc.DocumentLiveCheck(context.Background(), mongoProject)
	if err != nil || check.Advice != "" {
		t.Fatalf("check %+v %v", check, err)
	}
	h.sqlTables("table:nosql.todos\ntable:public.customers\n", nil)
	err = h.switchOn("orders", ownerFields)
	if !errors.Is(err, ErrSQLStillServed) || !strings.HasSuffix(err.Error(), edgeAdvice) || strings.Contains(err.Error(), "Drop") {
		t.Fatalf("refusal: %v", err)
	}
	if got := h.declaredNow(t); got != "" {
		t.Fatalf("filed %s", got)
	}
}
