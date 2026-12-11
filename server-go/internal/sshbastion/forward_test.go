package sshbastion

import (
	"context"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// tcpDialer connects every grant to one loopback TCP backend, so the
// bastion's side of the forward supports half-close like a real dial.
type tcpDialer struct{ addr string }

func (d tcpDialer) Dial(ctx context.Context, _ Grant) (net.Conn, error) {
	var dialer net.Dialer
	return dialer.DialContext(ctx, "tcp", d.addr)
}

// startTCPBackend serves one connection with handle on a loopback listener.
func startTCPBackend(t *testing.T, handle func(net.Conn)) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		handle(conn)
	}()
	return ln.Addr().String()
}

func openTCPForward(t *testing.T, backendAddr string) (*harness, ssh.Channel) {
	t.Helper()
	h := startBastionWith(t, allowAll(), bastionSetup{dialer: tcpDialer{addr: backendAddr}})
	client := h.login(t, newEd25519Signer(t), keyIDA)
	ch, reqs, err := client.OpenChannel("direct-tcpip", directTCPIPPayload(testProjectHost, testProjectPort))
	if err != nil {
		t.Fatalf("open forward: %v", err)
	}
	t.Cleanup(func() { _ = ch.Close() })
	go ssh.DiscardRequests(reqs)
	return h, ch
}

// printf q | ssh -W: the client sends, half-closes, and still reads the reply
// the backend writes after it saw EOF.
func TestClientEOFStillDeliversTheBackendsReply(t *testing.T) {
	addr := startTCPBackend(t, func(conn net.Conn) {
		defer conn.Close()
		query, err := io.ReadAll(conn)
		if err != nil {
			return
		}
		_, _ = conn.Write(append([]byte("reply:"), query...))
	})
	_, ch := openTCPForward(t, addr)
	if _, err := ch.Write([]byte("q")); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := ch.CloseWrite(); err != nil {
		t.Fatalf("close write: %v", err)
	}
	got := make(chan []byte, 1)
	go func() {
		reply, _ := io.ReadAll(ch)
		got <- reply
	}()
	select {
	case reply := <-got:
		if string(reply) != "reply:q" {
			t.Fatalf("reply = %q, want %q", reply, "reply:q")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no reply and no EOF after the backend answered")
	}
}

// A full channel close ends the forward even when the backend ignores EOF
// and never writes again, so nothing fails on its own to end the copy.
func TestClientCloseEndsAForwardToASilentBackend(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	addr := startTCPBackend(t, func(conn net.Conn) {
		defer conn.Close()
		_, _ = io.Copy(io.Discard, conn)
		<-release
	})
	h, ch := openTCPForward(t, addr)
	_ = ch.Close()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(h.logs.String(), "forward closed") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the forward stayed open after the client closed the channel")
}
