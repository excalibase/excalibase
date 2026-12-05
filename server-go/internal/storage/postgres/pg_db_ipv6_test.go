//go:build integration

package postgres

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const ipv6TestPrefix = "2001:db8:0:2a::/64"

func ipv6TestRange(t *testing.T, pool string) domain.DBIPv6Range {
	t.Helper()
	ipv6Range, err := domain.ParseDBIPv6Range(ipv6TestPrefix, pool, []string{"2001:db8:0:2a::1"})
	if err != nil {
		t.Fatal(err)
	}
	return ipv6Range
}

func TestDBIPv6IsHeldOncePerProjectAndUnique(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	ipv6Range := ipv6TestRange(t, "2001:db8:0:2a:db00::/72")
	if _, held, err := store.GetDatabaseIPv6(ctx, "proj-a"); err != nil || held {
		t.Fatalf("nothing allocated yet = %v, %v", held, err)
	}
	first, err := store.AllocateDatabaseIPv6(ctx, "proj-a", ipv6Range, testQuarantine)
	if err != nil || !ipv6Range.Contains(first) {
		t.Fatalf("allocate = %v, %v", first, err)
	}
	again, err := store.AllocateDatabaseIPv6(ctx, "proj-a", ipv6Range, testQuarantine)
	if err != nil || again != first {
		t.Fatalf("a retried allocation keeps %v, got %v, %v", first, again, err)
	}
	if got, held, err := store.GetDatabaseIPv6(ctx, "proj-a"); err != nil || !held || got != first {
		t.Fatalf("get = %v, %v, %v", got, held, err)
	}
	// The unique index is the backstop the allocator's lock relies on.
	_, err = store.db.ExecContext(ctx, `INSERT INTO database_ipv6_addresses (project_id, address) VALUES ('proj-b', $1)`, first.String())
	if err == nil {
		t.Fatal("two projects must never hold one address")
	}
	_, err = store.db.ExecContext(ctx, `INSERT INTO database_ipv6_addresses (project_id, address) VALUES ('proj-c', '203.0.113.1')`)
	if err == nil {
		t.Fatal("an IPv4 address must be refused")
	}
}

func TestDBIPv6ConcurrentAllocationsNeverCollide(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	ipv6Range := ipv6TestRange(t, "2001:db8:0:2a::100/124")
	var wg sync.WaitGroup
	got := make([]netip.Addr, 12)
	errs := make([]error, 12)
	for i := range got {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			got[i], errs[i] = store.AllocateDatabaseIPv6(ctx, "proj-"+string(rune('a'+i)), ipv6Range, testQuarantine)
		}(i)
	}
	wg.Wait()
	seen := map[netip.Addr]bool{}
	for i, addr := range got {
		if errs[i] != nil {
			t.Fatalf("allocation %d: %v", i, errs[i])
		}
		if seen[addr] {
			t.Fatalf("%v handed out twice", addr)
		}
		seen[addr] = true
	}
}

func TestDBIPv6ReleasedAddressIsQuarantined(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	// ::0 and ::1 of the /64 are skipped, so a /126 at its bottom holds two candidates.
	ipv6Range := ipv6TestRange(t, "2001:db8:0:2a::/126")
	first, err := store.AllocateDatabaseIPv6(ctx, "proj-old", ipv6Range, testQuarantine)
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.AllocateDatabaseIPv6(ctx, "proj-other", ipv6Range, testQuarantine)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ReleaseDatabaseIPv6(ctx, "proj-old", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.ReleaseDatabaseIPv6(ctx, "proj-old", time.Now()); err != nil {
		t.Fatalf("a retried release is a no-op: %v", err)
	}
	if _, held, _ := store.GetDatabaseIPv6(ctx, "proj-old"); held {
		t.Fatal("a released project holds nothing")
	}
	if _, err := store.AllocateDatabaseIPv6(ctx, "proj-new", ipv6Range, testQuarantine); !errors.Is(err, domain.ErrDBIPv6Exhausted) {
		t.Fatalf("a quarantined address is not reissued, got %v", err)
	}
	reissued, err := store.AllocateDatabaseIPv6(ctx, "proj-new", ipv6Range, 0)
	if err != nil || reissued != first || reissued == second {
		t.Fatalf("after the quarantine the address comes back: %v, %v", reissued, err)
	}
}
