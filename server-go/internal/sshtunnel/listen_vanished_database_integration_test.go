//go:build integration

package sshtunnel

import (
	"context"
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// EXC-1039: keepalives do not run while sent bytes are unacknowledged, so a
// listener that sends to a database that vanished waited about 16 minutes.
func TestListener_ASendToAVanishedDatabaseGivesUp(t *testing.T) {
	t.Parallel() // Waits out a real timeout on a network and servers of its own.
	if runtime.GOOS != "linux" {
		t.Skip("dials a container address, which only a Linux host routes to")
	}
	rig := newDeadPeerRig(t)
	ip, err := rig.pg.ContainerIP(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	listener := NewListener(fmt.Sprintf("postgres://platform:%s@%s:5432/platform_test?sslmode=disable", testutil.FixturePassword("ssh-listener-dead-peer"), ip))
	t.Cleanup(func() { _ = listener.Close() })
	if err := Listen(listener); err != nil {
		t.Fatal(err)
	}
	dockerNet(t, "disconnect", "-f", rig.net.Name, rig.pg.GetContainerID())
	done := make(chan error, 1)
	go func() { done <- listener.Ping() }()
	cut := time.Now()
	select {
	case err := <-done:
		if err == nil {
			t.Error("the ping succeeded against a vanished database")
		}
		t.Logf("the ping ended %v after the cut: %v", time.Since(cut).Round(time.Second), err)
	case <-time.After(35 * time.Second):
		t.Fatal("the ping was still waiting 35s after the database vanished")
	}
}
