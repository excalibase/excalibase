//go:build integration

package duework_test

import (
	"context"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"io"
	"log"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/excalibase/provisioning-poc/internal/duework"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

const testKind = storage.DueFunctionTasks

type countingHandler struct {
	mu    sync.Mutex
	ran   map[string]int
	next  time.Duration
	block time.Duration
	// started, when set, is closed the first time a row starts running.
	started chan struct{}
	once    sync.Once
}

func (h *countingHandler) Handle(_ context.Context, w storage.DueWork) duework.Outcome {
	h.mu.Lock()
	h.ran[w.ProjectID]++
	h.mu.Unlock()
	if h.started != nil {
		h.once.Do(func() { close(h.started) })
	}
	time.Sleep(h.block)
	return duework.Outcome{Next: time.Now().Add(h.next)}
}

func (h *countingHandler) count(project string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ran[project]
}

func platformStore(t *testing.T) *pgstore.Store {
	t.Helper()
	ctx := context.Background()
	password := testutil.FixturePassword("duework")
	if err := imagepull.EnsureLocal(ctx, testimages.Postgres16Alpine); err != nil {
		t.Fatal(err)
	}
	container, err := containerstart.Start(ctx, func() (*postgres.PostgresContainer, error) {
		return postgres.Run(ctx, testimages.Postgres16Alpine,
			postgres.WithDatabase("platform_test"), postgres.WithUsername("platform"), postgres.WithPassword(password), pgready.Wait())
	}, containerstart.Terminate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = container.Terminate(ctx) })
	host, _ := container.Host(ctx)
	port, _ := container.MappedPort(ctx, "5432/tcp")
	store, err := pgstore.New(fmt.Sprintf("postgres://platform:%s@%s:%s/platform_test?sslmode=disable", password, host, port.Port()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func replica(store storage.DueWorkStore, owner string, h duework.Handler, lease, heartbeat time.Duration) *duework.Dispatcher {
	return duework.New(duework.Config{
		Store: store, Owner: owner, Handlers: map[string]duework.Handler{testKind: h},
		Lease: lease, Heartbeat: heartbeat, Limit: 50, Concurrency: 50, Logger: log.New(io.Discard, "", 0),
	})
}

// Several replicas ticking at once run each due row once.
func TestReplicasRunEachDueRowOnce(t *testing.T) {
	store, ctx := platformStore(t), context.Background()
	handler := &countingHandler{ran: map[string]int{}, next: time.Hour}
	for i := range 60 {
		if err := store.SeedDueWork(ctx, testKind, fmt.Sprintf("p%02d", i), time.Now().Add(-time.Second), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for r := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d := replica(store, fmt.Sprintf("replica-%d", r), handler, time.Minute, 20*time.Second)
			for range 3 {
				d.Tick(ctx)
			}
		}()
	}
	wg.Wait()
	for i := range 60 {
		if n := handler.count(fmt.Sprintf("p%02d", i)); n != 1 {
			t.Fatalf("p%02d ran %d times, want 1", i, n)
		}
	}
}

// A replica that stops renewing loses the row once its lease runs out; the
// replica that takes over is the one whose result stands.
func TestARowOfADeadReplicaIsTakenOverAfterItsLeaseAndTheOldOwnerCannotOverwrite(t *testing.T) {
	store, ctx := platformStore(t), context.Background()
	if err := store.SeedDueWork(ctx, testKind, "p", time.Now().Add(-time.Second), time.Now()); err != nil {
		t.Fatal(err)
	}
	const lease = 1500 * time.Millisecond
	stalled := &countingHandler{ran: map[string]int{}, next: time.Hour, block: 4 * time.Second, started: make(chan struct{})}
	// A stalled replica believes it renews, but its renewals never reach the database.
	a := replica(silentRenewals{store}, "replica-a", stalled, lease, 100*time.Millisecond)
	done := make(chan struct{})
	go func() { a.Tick(ctx); close(done) }()
	// The lease runs from the claim, which happened before the handler started.
	select {
	case <-stalled.started:
	case <-time.After(30 * time.Second):
		t.Fatal("replica a never started the row")
	}
	startedAt := time.Now()

	var took atomic.Int32
	taker := &countingHandler{ran: map[string]int{}, next: 2 * time.Hour}
	b := replica(store, "replica-b", handlerFunc(func(c context.Context, w storage.DueWork) duework.Outcome {
		took.Add(1)
		return taker.Handle(c, w)
	}), lease, time.Hour)
	b.Tick(ctx) // inside a's lease: nothing to take
	if took.Load() != 0 {
		t.Fatal("b took a row whose lease was still live")
	}
	time.Sleep(time.Until(startedAt.Add(lease + 200*time.Millisecond)))
	b.Tick(ctx) // a's lease has run out
	if took.Load() != 1 {
		t.Fatalf("b ran the row %d times after the lease expired, want 1", took.Load())
	}
	<-done // a finishes late and tries to report
	if early, err := store.ClaimDueWork(ctx, "probe", time.Now().Add(90*time.Minute), time.Minute, 5, nil); err != nil || len(early) != 0 {
		t.Fatalf("row due again after 90 minutes (%+v, %v): the late owner overwrote the taker's two-hour due time", early, err)
	}
	if late, err := store.ClaimDueWork(ctx, "probe", time.Now().Add(150*time.Minute), time.Minute, 5, nil); err != nil || len(late) != 1 {
		t.Fatalf("row not due after the taker's two hours: %+v, %v", late, err)
	}
}

type handlerFunc func(context.Context, storage.DueWork) duework.Outcome

func (f handlerFunc) Handle(ctx context.Context, w storage.DueWork) duework.Outcome { return f(ctx, w) }

// silentRenewals answers every lease renewal as granted without telling the database.
type silentRenewals struct{ storage.DueWorkStore }

func (silentRenewals) ExtendDueWork(context.Context, string, string, string, time.Time, time.Duration) (bool, error) {
	return true, nil
}
