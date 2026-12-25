//go:build integration || live

package k8s

import (
	"testing"
	"time"
)

// slowSink takes its time over every write, as a store or a browser on a slow line does.
type slowSink struct {
	pause time.Duration
	n     int
}

func (s *slowSink) Write(p []byte) (int, error) {
	time.Sleep(s.pause)
	s.n += len(p)
	return len(p), nil
}

func waitForStreamPod(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Minute); !done(); time.Sleep(time.Second) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
	}
}
