package dbid

import (
	"context"
	"testing"
	"time"
)

type silentLookup struct{ release chan struct{} }

func (s silentLookup) DatabaseKey(context.Context, string) (string, bool, error) {
	<-s.release
	return "", false, nil
}

// EXC-1368: a server that stops talking is an error, never "no such database".
func TestResolve_AServerThatStopsTalkingIsAnError(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	r := NewResolver(silentLookup{release}, Options{})
	r.timeout = 20 * time.Millisecond
	if _, _, err := r.Resolve(context.Background(), "db-abc"); err == nil {
		t.Fatal("want an error")
	}
}
