package auth

import (
	"context"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/excalibase/provisioning-poc/internal/loginguard"
)

// ErrBusy means the waiting line was full or no turn came in time. Callers
// answer 503 with Retry-After.
var ErrBusy = ErrNoTurn

const (
	// Share of the container's memory password hashing may hold at once.
	gateMemoryPercent = 25
	// Share of the container's CPUs password hashing may occupy at once.
	gateCPUPercent = 50
)

// runIn executes fn when client's turn comes (an address, IPv6 grouped by /64;
// empty for none). It never looks at whether the account exists, which would
// tell a guesser which names are real by who gets refused.
func runIn(ctx context.Context, line *Line, client string, fn func()) error {
	release, err := line.Enter(ctx, client)
	if err != nil {
		return err
	}
	defer release()
	fn()
	return nil
}

// gateSlots sizes the gate as the smaller of a memory share and a CPU share,
// counting every run at the costliest stored hash, never below one so sign-in always works on a small container. An unknown
// memory limit (0) leaves the CPU share to decide.
func gateSlots(memoryBytes uint64, cpus int) int {
	slots := cpus * gateCPUPercent / 100
	if memoryBytes > 0 {
		byMemory := int(memoryBytes * gateMemoryPercent / 100 / (maxStoredMemory * 1024))
		if byMemory < slots || slots < 1 {
			slots = byMemory
		}
	}
	return max(slots, 1)
}

var passwordGate atomic.Pointer[Line]

func currentGate() *Line {
	if g := passwordGate.Load(); g != nil {
		return g
	}
	slots := gateSlots(containerMemoryLimit(), runtime.GOMAXPROCS(0))
	g := NewLine(slots, LineCapacity(slots, ProcessorShare()), lineWait)
	if passwordGate.CompareAndSwap(nil, g) {
		return g
	}
	return passwordGate.Load()
}

// RunInPasswordGate runs fn in a place of the shared line on behalf of client,
// exactly as a password check does. Tests use it to hold places and fill the
// line; it returns ErrBusy when it gets no turn.
func RunInPasswordGate(client string, fn func()) error {
	return runIn(context.Background(), currentGate(), client, fn)
}

// RunHashInPasswordGate runs fn, another slow hash of a secret, in a place of the
// shared line on behalf of client, exactly as a password check does. It returns
// ErrBusy when no turn comes or ctx ends first.
func RunHashInPasswordGate(ctx context.Context, client string, fn func()) error {
	return runIn(ctx, currentGate(), client, fn)
}

// ConfigurePasswordGate replaces the line (zero slots refuses everything) and
// returns a function that puts the previous one back.
func ConfigurePasswordGate(slots int, wait time.Duration) (restore func()) {
	previous := passwordGate.Swap(NewLine(slots, LineCapacity(slots, float64(slots)), wait))
	return func() { passwordGate.Store(previous) }
}

// PasswordGateWaiting is how many wait for a turn; for tests.
func PasswordGateWaiting() int { return currentGate().Waiting() }

// containerMemoryLimit is the cgroup limit, else host memory; 0 when unknown.
func containerMemoryLimit() uint64 {
	if limit := loginguard.ContainerMemoryLimit(); limit > 0 {
		return limit
	}
	return hostMemory()
}

func hostMemory() uint64 {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "MemTotal:" {
			kib, _ := strconv.ParseUint(fields[1], 10, 64)
			return kib * 1024
		}
	}
	return 0
}
