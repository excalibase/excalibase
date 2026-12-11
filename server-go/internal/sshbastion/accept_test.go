package sshbastion

import (
	"bufio"
	"errors"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// flakyListener fails its first Accepts the way a process out of file
// descriptors does, then accepts normally.
type flakyListener struct {
	net.Listener
	failures atomic.Int32
}

func (l *flakyListener) Accept() (net.Conn, error) {
	if l.failures.Add(-1) >= 0 {
		return nil, &net.OpError{Op: "accept", Net: "tcp", Err: os.NewSyscallError("accept4", syscall.EMFILE)}
	}
	return l.Listener.Accept()
}

func TestServeKeepsAcceptingAfterAFailedAccept(t *testing.T) {
	h := startBastionWith(t, allowAll(), bastionSetup{wrapListener: func(ln net.Listener) net.Listener {
		flaky := &flakyListener{Listener: ln}
		flaky.failures.Store(3)
		return flaky
	}})
	signer := newEd25519Signer(t)
	h.keys.register(t, signer.PublicKey(), keyIDA)
	if err := h.handshakeWithin(t, h.clientConfig(ssh.PublicKeys(signer))); err != nil {
		t.Fatalf("login after failed accepts: %v", err)
	}
	select {
	case <-h.served:
		t.Fatalf("Serve returned after a failed accept: %v", h.serveErr)
	default:
	}
}

func TestServeEndsWhenTheListenerIsClosed(t *testing.T) {
	var listener net.Listener
	h := startBastionWith(t, allowAll(), bastionSetup{wrapListener: func(ln net.Listener) net.Listener {
		listener = ln
		return ln
	}})
	_ = listener.Close()
	select {
	case <-h.served:
		if !errors.Is(h.serveErr, net.ErrClosed) {
			t.Fatalf("Serve returned %v, want net.ErrClosed", h.serveErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve kept running on a closed listener")
	}
}

// handshakeWithin logs in with cfg, giving up after a few seconds even when
// the server never answers (ClientConfig.Timeout covers only the TCP connect).
func (h *harness) handshakeWithin(t *testing.T, cfg *ssh.ClientConfig) error {
	t.Helper()
	conn, err := net.DialTimeout("tcp", h.addr, 5*time.Second)
	if err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	sconn, chans, reqs, err := ssh.NewClientConn(conn, h.addr, cfg)
	if err != nil {
		_ = conn.Close()
		return err
	}
	client := ssh.NewClient(sconn, chans, reqs)
	t.Cleanup(func() { _ = client.Close() })
	return nil
}

// readBanner reports whether the server sent its SSH version line on conn.
func readBanner(t *testing.T, conn net.Conn) bool {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := bufio.NewReader(conn).ReadString('\n')
	return err == nil && strings.HasPrefix(line, "SSH-2.0-")
}

func TestConnectionsBeyondThePendingHandshakeCapAreClosed(t *testing.T) {
	h := startBastionWith(t, allowAll(), bastionSetup{maxPendingHandshakes: 1})
	pending, err := net.Dial("tcp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	if !readBanner(t, pending) {
		t.Fatal("the first connection got no banner")
	}
	over, err := net.Dial("tcp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer over.Close()
	if readBanner(t, over) {
		t.Fatal("a connection over the cap was served")
	}

	_ = pending.Close()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		err := h.handshakeWithin(t, h.clientConfig())
		if err != nil && strings.Contains(err.Error(), "unable to authenticate") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the slot was not freed after the pending connection closed")
}
