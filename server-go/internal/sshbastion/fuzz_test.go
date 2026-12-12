package sshbastion

import (
	"context"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"
)

// fakeNewChannel is an incoming channel open that never touches a network.
type fakeNewChannel struct {
	chanType string
	extra    []byte

	mu       sync.Mutex
	accepted bool
	rejected bool
	reason   ssh.RejectionReason
}

func (c *fakeNewChannel) ChannelType() string { return c.chanType }
func (c *fakeNewChannel) ExtraData() []byte   { return c.extra }

func (c *fakeNewChannel) Accept() (ssh.Channel, <-chan *ssh.Request, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.accepted = true
	return nil, nil, errFakeAccept
}

func (c *fakeNewChannel) Reject(reason ssh.RejectionReason, _ string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rejected = true
	c.reason = reason
	return nil
}

type fakeAcceptError struct{}

func (fakeAcceptError) Error() string { return "fake channel cannot be accepted" }

var errFakeAccept = fakeAcceptError{}

func seedPayloads(f *testing.F) {
	f.Add(directTCPIPPayload(testProjectHost, testProjectPort))
	f.Add(directTCPIPPayload("proj-abcdefghij", 3306))
	f.Add(directTCPIPPayload(strings.Repeat("a", 255), 65535))
	f.Add(directTCPIPPayload("", 0))
	f.Add([]byte{})
	f.Add([]byte{0xff, 0xff, 0xff, 0xff})
	f.Add([]byte{0x00, 0x00, 0x00, 0x05, 'h', 'o'})
	f.Add(append(directTCPIPPayload("169.254.169.254", 80), 0x01))
}

func FuzzDirectTCPIPPayload(f *testing.F) {
	seedPayloads(f)
	f.Fuzz(func(t *testing.T, payload []byte) {
		target, err := parseDirectTCPIP(payload)
		if err != nil {
			return
		}
		if target.host == "" || len(target.host) > maxForwardHostBytes {
			t.Fatalf("accepted host of %d bytes", len(target.host))
		}
		if target.port < 1 || target.port > 65535 {
			t.Fatalf("accepted port %d", target.port)
		}
		if len(payload) > 4+maxForwardHostBytes+4+4+maxForwardHostBytes+4 {
			t.Fatalf("accepted a payload of %d bytes", len(payload))
		}
	})
}

// Any channel type and payload: no panic, a dial only after an allow, and an
// open either accepted or refused, never both or neither.
func FuzzChannelOpen(f *testing.F) {
	for _, chanType := range []string{"direct-tcpip", "session", "x11", "tun@openssh.com", "direct-streamlocal@openssh.com", ""} {
		f.Add(chanType, directTCPIPPayload(testProjectHost, testProjectPort), true)
		f.Add(chanType, []byte{0, 0, 0, 1}, false)
	}
	f.Fuzz(func(t *testing.T, chanType string, payload []byte, allow bool) {
		auth := &fakeAuthorizer{grant: Grant{Allow: allow, SessionID: testSessionID, UserID: "u", ProjectID: "p", InternalHost: "h", InternalPort: 5432}}
		if !allow {
			auth.grant = Grant{Reason: "forbidden"}
		}
		dialer := &fakeDialer{}
		server, err := New(Config{HostKey: newHostKey(t), Keys: newFakeKeys(), Authorizer: auth, Dialer: dialer, Reports: &fakeSink{}, DenyList: &fakeDeny{}, Events: &fakeEvents{}, Rechecker: &fakeRecheck{}})
		if err != nil {
			t.Fatal(err)
		}
		nc := &fakeNewChannel{chanType: chanType, extra: payload}
		server.handleChannel(context.Background(), identity{keyID: keyIDA, channels: newSlots()}, "198.51.100.7", nc)
		defer dialer.closeBackends()

		if dialer.dialCount() > 0 && (!allow || chanType != channelDirectTCPIP) {
			t.Fatalf("dialled for type %q with allow=%v", chanType, allow)
		}
		if nc.accepted == nc.rejected {
			t.Fatalf("accepted=%v rejected=%v: an open must get exactly one answer", nc.accepted, nc.rejected)
		}
		if chanType != channelDirectTCPIP && nc.reason != ssh.UnknownChannelType {
			t.Fatalf("channel type %q refused with %v", chanType, nc.reason)
		}
	})
}

// feedRequest runs one request with arbitrary name and payload through a
// request handler, the way the connection would deliver it.
func feedRequest(serve func(<-chan *ssh.Request), name string, payload []byte) {
	reqs := make(chan *ssh.Request, 1)
	reqs <- &ssh.Request{Type: name, Payload: payload}
	close(reqs)
	serve(reqs)
}

func newFuzzServer(t *testing.T) *Server {
	t.Helper()
	server, err := New(Config{HostKey: newHostKey(t), Keys: newFakeKeys(), Authorizer: allowAll(), Dialer: &fakeDialer{}, Reports: &fakeSink{}, DenyList: &fakeDeny{}, Events: &fakeEvents{}, Rechecker: &fakeRecheck{}})
	if err != nil {
		t.Fatal(err)
	}
	return server
}

func FuzzGlobalRequest(f *testing.F) {
	for _, name := range []string{"tcpip-forward", "cancel-tcpip-forward", "streamlocal-forward@openssh.com",
		"cancel-streamlocal-forward@openssh.com", "keepalive@openssh.com", "no-more-sessions@openssh.com", "", "\x00"} {
		f.Add(name, []byte{0, 0, 0, 7, '0', '.', '0', '.', '0', '.', '0', 0, 0, 0, 22})
	}
	f.Fuzz(func(t *testing.T, name string, payload []byte) {
		server := newFuzzServer(t)
		feedRequest(server.serveGlobalRequests, name, payload)
		want := int64(1)
		if name == "keepalive@openssh.com" || name == "no-more-sessions@openssh.com" {
			want = 0
		}
		if got := server.Stats().RefusedRequests; got != want {
			t.Fatalf("global request %q counted %d refusals, want %d", name, got, want)
		}
	})
}

func FuzzChannelRequest(f *testing.F) {
	for _, name := range []string{"pty-req", "shell", "exec", "subsystem", "env", "x11-req",
		"auth-agent-req@openssh.com", "signal", "window-change", "", "\xff"} {
		f.Add(name, []byte{0, 0, 0, 2, 'i', 'd'})
	}
	f.Fuzz(func(t *testing.T, name string, payload []byte) {
		server := newFuzzServer(t)
		feedRequest(server.serveChannelRequests, name, payload)
		if got := server.Stats().RefusedRequests; got != 1 {
			t.Fatalf("channel request %q counted %d refusals, want 1", name, got)
		}
	})
}
