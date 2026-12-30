//go:build integration

package dockerapps

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
)

var (
	hostTurn     sync.Once
	hostTurnFile *os.File
	errHostTurn  error
)

// takeTheHost waits until no other test process uses this Docker host, and keeps it until this
// process ends. The runtime looks after every app container on its host, so two test processes at the
// same time remove and reconnect each other's containers.
func takeTheHost(t *testing.T) {
	t.Helper()
	hostTurn.Do(func() {
		path := filepath.Join(os.TempDir(), "excalibase-dockerapps-tests.lock")
		if hostTurnFile, errHostTurn = os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600); errHostTurn != nil {
			return
		}
		errHostTurn = syscall.Flock(int(hostTurnFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if errors.Is(errHostTurn, syscall.EWOULDBLOCK) {
			log.Printf("waiting for another test process to give up the Docker host (lock %s)", path)
			errHostTurn = syscall.Flock(int(hostTurnFile.Fd()), syscall.LOCK_EX)
		}
	})
	if errHostTurn != nil {
		t.Fatalf("wait for the Docker host: %v", errHostTurn)
	}
}
