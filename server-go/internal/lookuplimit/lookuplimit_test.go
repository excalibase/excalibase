package lookuplimit

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// drainAllTo leaves `left` tokens in the shared allowance, each spent from its own address.
func drainAllTo(t *testing.T, l *Limits, left int) {
	t.Helper()
	for i := 0; i < allBurst-left; i++ {
		if _, ok := l.Admit(false, fmt.Sprintf("10.0.%d.%d", i/250, i%250)); !ok {
			t.Fatalf("lookup %d refused while the shared allowance had room", i)
		}
	}
}

func TestAFoundIDGetsItsAllowanceBackAfterTheClockMoved(t *testing.T) {
	for _, move := range []time.Duration{0, 5 * time.Millisecond} {
		clock := newFakeClock()
		l := New(clock.Now)
		drainAllTo(t, l, 1)
		ticket, ok := l.Admit(false, "192.0.2.1")
		if !ok {
			t.Fatalf("clock moved %v: the last token was refused", move)
		}
		clock.Add(move)
		if _, ok := l.Admit(false, "192.0.2.2"); ok {
			t.Fatalf("clock moved %v: admitted with nothing left, the check below proves nothing", move)
		}
		ticket.Found()
		if _, ok := l.Admit(false, "192.0.2.3"); !ok {
			t.Errorf("clock moved %v: the next id was refused after the found one gave its token back", move)
		}
	}
}

func TestRealIDsAllAnswerWithTheRealClockAndManyCallers(t *testing.T) {
	l := New(time.Now)
	var served, refused atomic.Int64
	var wg sync.WaitGroup
	end := time.Now().Add(500 * time.Millisecond)
	for g := 0; g < 32; g++ {
		wg.Add(1)
		go func(address string) {
			defer wg.Done()
			for time.Now().Before(end) {
				ticket, ok := l.Admit(false, address)
				if !ok {
					refused.Add(1)
					time.Sleep(5 * time.Millisecond)
					continue
				}
				time.Sleep(5 * time.Millisecond)
				ticket.Found()
				served.Add(1)
			}
		}(fmt.Sprintf("192.0.2.%d", g))
	}
	wg.Wait()
	if served.Load() == 0 || refused.Load() != 0 {
		t.Errorf("served %d, refused %d; want every found id served", served.Load(), refused.Load())
	}
}

// lookupBound is what the shared allowance may let through in elapsed: a full start and what it earns.
func lookupBound(elapsed time.Duration) float64 {
	return allBurst + allPerSecond*elapsed.Seconds() + 1
}

func TestUnknownIDsCostABoundedNumberOfLookupsWithManyCallers(t *testing.T) {
	l := New(time.Now)
	var lookups atomic.Int64
	var wg sync.WaitGroup
	start := time.Now()
	end := start.Add(500 * time.Millisecond)
	for g := 0; g < 128; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; time.Now().Before(end); i++ {
				if _, ok := l.Admit(false, fmt.Sprintf("a-%d", (g*7919+i)%1000)); !ok {
					time.Sleep(5 * time.Millisecond)
					continue
				}
				lookups.Add(1)
				time.Sleep(5 * time.Millisecond)
			}
		}(g)
	}
	wg.Wait()
	elapsed := time.Since(start)
	if float64(lookups.Load()) > lookupBound(elapsed) {
		t.Errorf("%d lookups in %v, more than %.0f", lookups.Load(), elapsed, lookupBound(elapsed))
	}
}

func TestAnAllowanceIsNeverGivenBackTwice(t *testing.T) {
	t.Run("one ticket found twice at once", oneTicketFoundTwiceAtOnce)
	t.Run("many callers, real clock", manyCallersFindingTwice)
}

func oneTicketFoundTwiceAtOnce(t *testing.T) {
	clock := newFakeClock()
	l := New(clock.Now)
	drainAllTo(t, l, 1)
	ticket, ok := l.Admit(false, "192.0.2.1")
	if !ok {
		t.Fatal("the last token was refused")
	}
	var both sync.WaitGroup
	both.Add(2)
	for i := 0; i < 2; i++ {
		go func() { defer both.Done(); ticket.Found() }()
	}
	both.Wait()
	if _, ok := l.Admit(false, "192.0.2.2"); !ok {
		t.Fatal("the token given back was not there")
	}
	if _, ok := l.Admit(false, "192.0.2.3"); ok {
		t.Error("a second lookup was admitted: the token came back twice")
	}
}

// findTwice calls Found from two goroutines at once.
func findTwice(ticket *Ticket) {
	var both sync.WaitGroup
	both.Add(1)
	go func() { defer both.Done(); ticket.Found() }()
	ticket.Found()
	both.Wait()
}

func manyCallersFindingTwice(t *testing.T) {
	l := New(time.Now)
	var misses atomic.Int64
	var wg sync.WaitGroup
	start := time.Now()
	end := start.Add(500 * time.Millisecond)
	for g := 0; g < 32; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; time.Now().Before(end); i++ {
				ticket, ok := l.Admit(false, fmt.Sprintf("a-%d", (g*7919+i)%1000))
				time.Sleep(5 * time.Millisecond)
				switch {
				case !ok:
				case i%2 == 0:
					misses.Add(1)
				default:
					findTwice(ticket)
				}
			}
		}(g)
	}
	wg.Wait()
	elapsed := time.Since(start)
	if float64(misses.Load()) > lookupBound(elapsed) {
		t.Errorf("%d unknown ids looked up in %v, more than %.0f", misses.Load(), elapsed, lookupBound(elapsed))
	}
	l.all.mu.Lock()
	tokens := l.all.tokens
	l.all.mu.Unlock()
	if tokens > allBurst {
		t.Errorf("shared allowance holds %.2f, above its %d", tokens, allBurst)
	}
}

func TestEachInternalCallerHasItsOwnAllowance(t *testing.T) {
	clock := newFakeClock()
	l := New(clock.Now)
	refusedA := 0
	for second := 0; second < 3; second++ {
		for i := 0; i < 250; i++ {
			if _, ok := l.Admit(true, "10.1.0.1"); !ok {
				refusedA++
			}
			if i == 249 {
				// at the same moment as the busy caller's last lookup of this second
				ticket, ok := l.Admit(true, "10.1.0.2")
				if !ok {
					t.Fatalf("second %d: the other internal caller was refused", second)
				}
				ticket.Found()
			}
			clock.Add(4 * time.Millisecond)
		}
	}
	if refusedA == 0 {
		t.Error("the busy internal caller was never refused: its allowance is not there")
	}
	if _, ok := l.Admit(false, "192.0.2.1"); !ok {
		t.Error("an internal caller spent the public shared allowance")
	}
}

func TestARefusedAddressSpendsNothingShared(t *testing.T) {
	clock := newFakeClock()
	l := New(clock.Now)
	admitted := 0
	for i := 0; i < 1000; i++ {
		if _, ok := l.Admit(false, "192.0.2.1"); ok {
			admitted++
		}
	}
	if admitted != addressBurst {
		t.Fatalf("one address was admitted %d times, want %d", admitted, addressBurst)
	}
	for i := 0; i < allBurst-addressBurst; i++ {
		if _, ok := l.Admit(false, fmt.Sprintf("198.51.100.%d", i)); !ok {
			t.Fatalf("address %d refused: the refused one spent the shared allowance", i)
		}
	}

	// and back: a refusal by the shared allowance leaves the caller's own untouched.
	for i := 0; i < 30; i++ {
		if _, ok := l.Admit(false, "203.0.113.1"); ok {
			t.Fatal("admitted with the shared allowance empty")
		}
	}
	own := l.caller(false, "203.0.113.1", clock.Now())
	own.mu.Lock()
	tokens := own.tokens
	own.mu.Unlock()
	if tokens != addressBurst {
		t.Errorf("the address holds %.0f after refusals by the shared allowance, want %d", tokens, addressBurst)
	}
}

func TestTheAddressMapStaysBounded(t *testing.T) {
	l := New(newFakeClock().Now)
	for i := 0; i < 2*maxAddresses+5; i++ {
		l.Admit(false, fmt.Sprintf("a-%d", i))
	}
	for i := 0; i < 2*maxPeers+5; i++ {
		l.Admit(true, fmt.Sprintf("p-%d", i))
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.public) > maxAddresses || len(l.internal) > maxPeers {
		t.Errorf("held %d addresses and %d peers, want at most %d and %d", len(l.public), len(l.internal), maxAddresses, maxPeers)
	}
}
