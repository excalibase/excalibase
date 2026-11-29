//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"
)

// EXC-906: readiness must not queue behind the requests it is judging. With every
// pool connection in use, the probe connection still answers.
func TestProbeDBAnswersWhileTheMainPoolIsExhausted(t *testing.T) {
	store, err := Open(testStore(t).databaseURL, 1, true)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	held, err := store.DB().Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	busy, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := store.DB().PingContext(busy); err == nil {
		t.Fatal("the main pool should be exhausted for this test to mean anything")
	}

	probe, cancelProbe := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelProbe()
	if err := store.ProbeDB().PingContext(probe); err != nil {
		t.Fatalf("probe connection: %v", err)
	}
}
