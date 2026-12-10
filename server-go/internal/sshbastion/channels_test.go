package sshbastion

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

const keyIDA = "sshk_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func TestSessionChannelIsRefused(t *testing.T) {
	h := startBastion(t, allowAll())
	client := h.login(t, newEd25519Signer(t), keyIDA)

	session, err := client.NewSession()
	if err == nil {
		_ = session.Close()
		t.Fatal("a session channel was accepted")
	}
	assertOpenRejected(t, err, ssh.UnknownChannelType)
	if h.auth.recorded() != nil || h.dialer.dialCount() != 0 {
		t.Fatal("a refused session reached the authorizer or the dialer")
	}
}

// Shell, exec, subsystem, pty, env, agent and x11 all need a session first;
// with sessions refused, none can even be asked for.
func TestEverySessionFeatureIsUnreachable(t *testing.T) {
	h := startBastion(t, allowAll())
	client := h.login(t, newEd25519Signer(t), keyIDA)

	attempts := map[string]func(*ssh.Session) error{
		"shell":     func(s *ssh.Session) error { return s.Shell() },
		"exec":      func(s *ssh.Session) error { return s.Start("id") },
		"subsystem": func(s *ssh.Session) error { return s.RequestSubsystem("sftp") },
		"pty":       func(s *ssh.Session) error { return s.RequestPty("xterm", 40, 80, ssh.TerminalModes{}) },
		"env":       func(s *ssh.Session) error { return s.Setenv("LD_PRELOAD", "/tmp/x.so") },
	}
	for name, attempt := range attempts {
		t.Run(name, func(t *testing.T) {
			session, err := client.NewSession()
			if err == nil {
				defer session.Close()
				if attempt(session) == nil {
					t.Fatalf("%s succeeded", name)
				}
				t.Fatalf("a session opened for %s", name)
			}
			assertOpenRejected(t, err, ssh.UnknownChannelType)
		})
	}
}

func TestOtherChannelTypesAreRefused(t *testing.T) {
	h := startBastion(t, allowAll())
	client := h.login(t, newEd25519Signer(t), keyIDA)

	for _, chanType := range []string{
		"session", "x11", "forwarded-tcpip", "tun@openssh.com", "direct-streamlocal@openssh.com",
		"auth-agent@openssh.com", "direct-tcpip-but-not", "DIRECT-TCPIP", "",
	} {
		t.Run(chanType, func(t *testing.T) {
			ch, _, err := client.OpenChannel(chanType, directTCPIPPayload(testProjectHost, testProjectPort))
			if err == nil {
				_ = ch.Close()
				t.Fatalf("channel type %q was accepted", chanType)
			}
			assertOpenRejected(t, err, ssh.UnknownChannelType)
		})
	}
	if h.auth.recorded() != nil || h.dialer.dialCount() != 0 {
		t.Fatal("a refused channel type reached the authorizer or the dialer")
	}
	if got := h.server.Stats().RefusedChannels; got != 9 {
		t.Fatalf("refused channels counted = %d, want 9", got)
	}
}

func TestRequestsOnAForwardAreRefused(t *testing.T) {
	h := startBastion(t, allowAll())
	client := h.login(t, newEd25519Signer(t), keyIDA)
	ch, reqs, err := client.OpenChannel("direct-tcpip", directTCPIPPayload(testProjectHost, testProjectPort))
	if err != nil {
		t.Fatalf("open forward: %v", err)
	}
	defer ch.Close()
	go ssh.DiscardRequests(reqs)

	for _, name := range []string{
		"pty-req", "shell", "exec", "subsystem", "env", "x11-req", "auth-agent-req@openssh.com",
		"signal", "window-change", "exit-status", "eow@openssh.com", "anything",
	} {
		ok, err := ch.SendRequest(name, true, ssh.Marshal(struct{ Value string }{"id"}))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if ok {
			t.Fatalf("request %q on a forward was accepted", name)
		}
	}
	echoRoundTrip(t, ch, "still a plain forward")
	if got := h.server.Stats().RefusedRequests; got != 12 {
		t.Fatalf("refused requests counted = %d, want 12", got)
	}
}

func TestGlobalRequestsAreRefused(t *testing.T) {
	h := startBastion(t, allowAll())
	client := h.login(t, newEd25519Signer(t), keyIDA)

	if ln, err := client.Listen("tcp", "127.0.0.1:0"); err == nil {
		_ = ln.Close()
		t.Fatal("tcpip-forward (ssh -R) was accepted")
	}
	if ln, err := client.ListenUnix("/tmp/excalibase-bastion-test.sock"); err == nil {
		_ = ln.Close()
		t.Fatal("streamlocal-forward was accepted")
	}
	for _, name := range []string{
		"tcpip-forward", "cancel-tcpip-forward", "streamlocal-forward@openssh.com",
		"cancel-streamlocal-forward@openssh.com", "hostkeys-prove-00@openssh.com", "unknown@example.com",
	} {
		ok, _, err := client.SendRequest(name, true, ssh.Marshal(struct {
			Addr string
			Port uint32
		}{"0.0.0.0", 0}))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if ok {
			t.Fatalf("global request %q was accepted", name)
		}
	}
}

func TestKeepaliveAndNoMoreSessionsAreBenign(t *testing.T) {
	h := startBastion(t, allowAll())
	client := h.login(t, newEd25519Signer(t), keyIDA)

	if _, _, err := client.SendRequest("keepalive@openssh.com", true, nil); err != nil {
		t.Fatalf("keepalive: %v", err)
	}
	if _, _, err := client.SendRequest("no-more-sessions@openssh.com", false, nil); err != nil {
		t.Fatalf("no-more-sessions: %v", err)
	}
	ch, reqs, err := client.OpenChannel("direct-tcpip", directTCPIPPayload(testProjectHost, testProjectPort))
	if err != nil {
		t.Fatalf("the connection stopped working after a keepalive: %v", err)
	}
	defer ch.Close()
	go ssh.DiscardRequests(reqs)
	echoRoundTrip(t, ch, "alive")
}

func TestForwardReachesTheDialledBackend(t *testing.T) {
	h := startBastion(t, allowAll())
	client := h.login(t, newEd25519Signer(t), keyIDA)

	ch, reqs, err := client.OpenChannel("direct-tcpip", directTCPIPPayload(testProjectHost, testProjectPort))
	if err != nil {
		t.Fatalf("open forward: %v", err)
	}
	defer ch.Close()
	go ssh.DiscardRequests(reqs)
	echoRoundTrip(t, ch, "SELECT 1")

	calls := h.auth.recorded()
	if len(calls) != 1 {
		t.Fatalf("authorize calls = %d, want 1", len(calls))
	}
	want := AuthorizeRequest{KeyID: keyIDA, Host: testProjectHost, Port: testProjectPort, ClientIP: "127.0.0.1"}
	if calls[0] != want {
		t.Fatalf("authorize got %+v, want %+v", calls[0], want)
	}
	if h.dialer.dialCount() != 1 {
		t.Fatalf("dials = %d, want 1", h.dialer.dialCount())
	}
}

func TestEveryOpenIsAuthorizedOnItsOwn(t *testing.T) {
	h := startBastion(t, allowAll())
	client := h.login(t, newEd25519Signer(t), keyIDA)
	for range 3 {
		ch, reqs, err := client.OpenChannel("direct-tcpip", directTCPIPPayload(testProjectHost, testProjectPort))
		if err != nil {
			t.Fatalf("open forward: %v", err)
		}
		go ssh.DiscardRequests(reqs)
		_ = ch.Close()
	}
	if got := len(h.auth.recorded()); got != 3 {
		t.Fatalf("authorize calls = %d, want one per open (3)", got)
	}
}

func TestRefusedOpenLooksTheSameForEveryReason(t *testing.T) {
	cases := map[string]*fakeAuthorizer{
		"no such target":             {grant: Grant{Reason: "no_such_target"}},
		"forbidden":                  {grant: Grant{Reason: "forbidden"}},
		"switch off":                 {grant: Grant{Reason: "switch_off"}},
		"control plane down":         {err: errors.New("dial tcp: connection refused")},
		"allow without a host":       {grant: Grant{Allow: true, InternalPort: testProjectPort}},
		"allow without a port":       {grant: Grant{Allow: true, InternalHost: "x"}},
		"allow with a negative port": {grant: Grant{Allow: true, InternalHost: "x", InternalPort: -1}},
		"allow with a port too big":  {grant: Grant{Allow: true, InternalHost: "x", InternalPort: maxPort + 1}},
	}
	for name, auth := range cases {
		t.Run(name, func(t *testing.T) {
			h := startBastion(t, auth)
			client := h.login(t, newEd25519Signer(t), keyIDA)
			_, _, err := client.OpenChannel("direct-tcpip", directTCPIPPayload(testProjectHost, testProjectPort))
			openErr := assertOpenRejected(t, err, ssh.Prohibited)
			if openErr.Message != "administratively prohibited" {
				t.Fatalf("refusal text = %q", openErr.Message)
			}
			if h.dialer.dialCount() != 0 {
				t.Fatal("a refused open was dialled")
			}
		})
	}
}

func TestMalformedForwardPayloadIsRefusedBeforeAuthorize(t *testing.T) {
	type payload struct {
		Host     string
		Port     uint32
		OrigAddr string
		OrigPort uint32
	}
	full := ssh.Marshal(payload{testProjectHost, testProjectPort, "127.0.0.1", 1})
	cases := map[string][]byte{
		"empty":         nil,
		"truncated":     full[:len(full)-2],
		"trailing junk": append(append([]byte(nil), full...), 0x00),
		"empty host":    ssh.Marshal(payload{"", testProjectPort, "127.0.0.1", 1}),
		"long host":     ssh.Marshal(payload{strings.Repeat("a", 256), testProjectPort, "127.0.0.1", 1}),
		"port zero":     ssh.Marshal(payload{testProjectHost, 0, "127.0.0.1", 1}),
		"port too big":  ssh.Marshal(payload{testProjectHost, 65536, "127.0.0.1", 1}),
		"orig too big":  ssh.Marshal(payload{testProjectHost, testProjectPort, "127.0.0.1", 70000}),
		"long orig":     ssh.Marshal(payload{testProjectHost, testProjectPort, strings.Repeat("b", 256), 1}),
	}
	h := startBastion(t, allowAll())
	client := h.login(t, newEd25519Signer(t), keyIDA)
	for name, extra := range cases {
		t.Run(name, func(t *testing.T) {
			_, _, err := client.OpenChannel("direct-tcpip", extra)
			assertOpenRejected(t, err, ssh.Prohibited)
		})
	}
	if h.auth.recorded() != nil {
		t.Fatal("a malformed payload reached the authorizer")
	}
}

func TestDialFailureRefusesTheOpen(t *testing.T) {
	h := startBastion(t, allowAll())
	h.dialer.fail = errors.New("connection refused")
	client := h.login(t, newEd25519Signer(t), keyIDA)
	_, _, err := client.OpenChannel("direct-tcpip", directTCPIPPayload(testProjectHost, testProjectPort))
	assertOpenRejected(t, err, ssh.ConnectionFailed)
}

func TestBackendCloseEndsTheChannel(t *testing.T) {
	h := startBastion(t, allowAll())
	client := h.login(t, newEd25519Signer(t), keyIDA)
	ch, reqs, err := client.OpenChannel("direct-tcpip", directTCPIPPayload(testProjectHost, testProjectPort))
	if err != nil {
		t.Fatalf("open forward: %v", err)
	}
	defer ch.Close()
	go ssh.DiscardRequests(reqs)
	echoRoundTrip(t, ch, "x")
	h.dialer.closeBackends()

	done := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, ch)
		done <- err
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the channel stayed open after the backend closed")
	}
}

func TestClientCloseClosesTheBackend(t *testing.T) {
	h := startBastion(t, allowAll())
	client := h.login(t, newEd25519Signer(t), keyIDA)
	ch, reqs, err := client.OpenChannel("direct-tcpip", directTCPIPPayload(testProjectHost, testProjectPort))
	if err != nil {
		t.Fatalf("open forward: %v", err)
	}
	go ssh.DiscardRequests(reqs)
	echoRoundTrip(t, ch, "x")
	_ = ch.Close()

	h.dialer.mu.Lock()
	backend := h.dialer.backends[0]
	h.dialer.mu.Unlock()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_ = backend.SetWriteDeadline(time.Now().Add(50 * time.Millisecond))
		_, err := backend.Write([]byte("y"))
		if errors.Is(err, io.ErrClosedPipe) {
			return
		}
	}
	t.Fatal("the backend stayed open after the client closed the channel")
}
