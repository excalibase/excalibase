package handler

import (
	"context"
	"database/sql"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
)

// A handler without the resolver syncs no cron, and boot needs to be able to
// see that.
func TestHasProjectDB_ReportsWhetherTheResolverIsWired(t *testing.T) {
	h := NewFunctionHandler(edgefn.NewFunctionStore(t.TempDir()), nil, nil, nil, nil, "")
	if h.HasProjectDB() {
		t.Fatal("a handler with no resolver reported one")
	}
	h.SetSchedulerDBFn(func(context.Context, string) (*sql.DB, error) { return nil, nil })
	if !h.HasProjectDB() {
		t.Fatal("a wired resolver was not reported")
	}
}
