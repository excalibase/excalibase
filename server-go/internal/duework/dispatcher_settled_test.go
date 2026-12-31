package duework

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A handler that wrote the row's end with its own data is not written over, and nothing follows it up.
func TestARowTheHandlerSettledIsNotWrittenAgain(t *testing.T) {
	store, followed := newFakeStore(row("k", "p", 1)), false
	d := newDispatcher(store, map[string]Handler{"k": handlerFunc(func(context.Context, storage.DueWork) Outcome {
		return Outcome{Settled: true, Next: clock, Then: func(context.Context) { followed = true }}
	})})
	d.Tick(context.Background())
	done, failed, released, deleted := store.snapshot()
	if len(done)+len(failed)+len(released)+len(deleted) != 0 || followed {
		t.Fatalf("completed=%+v failed=%+v released=%+v deleted=%+v followed=%v", done, failed, released, deleted, followed)
	}
}
