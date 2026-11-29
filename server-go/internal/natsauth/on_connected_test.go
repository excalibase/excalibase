package natsauth

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/nats-io/nats.go"
)

// A subscriber that was off the bus missed what was published meanwhile, so a
// publisher re-announces on the first connection and on every reconnect.
func TestOnConnectedRunsOnTheFirstConnectionAndEveryReconnectAndKeepsTheGauge(t *testing.T) {
	const client = "natsauth-test-on-connected"
	runs := 0
	var applied nats.Options
	for _, opt := range OnConnected(BaseOptions(client), func() { runs++ }) {
		if err := opt(&applied); err != nil {
			t.Fatalf("applying an option: %v", err)
		}
	}

	applied.ConnectedCB(nil)
	if runs != 1 || !metrics.NatsConnected(client) {
		t.Fatalf("first connection: runs=%d connected=%v", runs, metrics.NatsConnected(client))
	}
	applied.DisconnectedErrCB(nil, nil)
	if runs != 1 {
		t.Fatalf("a disconnect must not run the hook: runs=%d", runs)
	}
	applied.ReconnectedCB(nil)
	if runs != 2 || !metrics.NatsConnected(client) {
		t.Fatalf("reconnect: runs=%d connected=%v", runs, metrics.NatsConnected(client))
	}
}
