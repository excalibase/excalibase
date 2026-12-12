package sshbastion

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	testProjectHost = "proj-abcdefghij.db.example.test"
	testProjectPort = 5432
	testUser        = "tunnel"
)

// fakeKeys is the local key copy: fingerprint -> key id. It records every
// fingerprint it was asked about.
type fakeKeys struct {
	mu      sync.Mutex
	ids     map[string]string
	lookups []string
}

func newFakeKeys() *fakeKeys { return &fakeKeys{ids: map[string]string{}} }

func (k *fakeKeys) register(t *testing.T, pub ssh.PublicKey, keyID string) {
	t.Helper()
	k.mu.Lock()
	defer k.mu.Unlock()
	k.ids[ssh.FingerprintSHA256(pub)] = keyID
}

func (k *fakeKeys) KeyIDFor(fingerprint string) (string, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.lookups = append(k.lookups, fingerprint)
	id, ok := k.ids[fingerprint]
	return id, ok
}

func (k *fakeKeys) lookupCount() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.lookups)
}

func (k *fakeKeys) lookedUp(fingerprint string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, seen := range k.lookups {
		if seen == fingerprint {
			return true
		}
	}
	return false
}

// fakeAuthorizer answers every open with grant (or err) and records the calls.
type fakeAuthorizer struct {
	mu    sync.Mutex
	grant Grant
	err   error
	calls []AuthorizeRequest
}

func allowAll() *fakeAuthorizer {
	return &fakeAuthorizer{grant: Grant{Allow: true, SessionID: testSessionID, UserID: "user-1", ProjectID: "proj-abcdefghij",
		Engine: "postgres", InternalHost: "proj-abcdefghij-rw.proj-abcdefghij.svc", InternalPort: testProjectPort}}
}

func (a *fakeAuthorizer) Authorize(_ context.Context, req AuthorizeRequest) (Grant, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, req)
	return a.grant, a.err
}

func (a *fakeAuthorizer) recorded() []AuthorizeRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]AuthorizeRequest(nil), a.calls...)
}

// fakeDialer connects every grant to an in-memory echo backend unless fail is
// set, and records each grant it was asked to dial.
type fakeDialer struct {
	mu       sync.Mutex
	fail     error
	dials    []Grant
	backends []net.Conn
}

func (d *fakeDialer) Dial(_ context.Context, grant Grant) (net.Conn, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.dials = append(d.dials, grant)
	if d.fail != nil {
		return nil, d.fail
	}
	bastionSide, backendSide := net.Pipe()
	d.backends = append(d.backends, backendSide)
	go func() {
		_, _ = io.Copy(backendSide, backendSide)
		_ = backendSide.Close()
	}()
	return bastionSide, nil
}

func (d *fakeDialer) dialCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.dials)
}

func (d *fakeDialer) closeBackends() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, backend := range d.backends {
		_ = backend.Close()
	}
}

type harness struct {
	addr    string
	hostKey ssh.PublicKey
	server  *Server
	keys    *fakeKeys
	auth    *fakeAuthorizer
	dialer  *fakeDialer
	reports *fakeSink
	deny    *fakeDeny
	events  *fakeEvents
	recheck *fakeRecheck
	logs    *lockedBuffer
	// hostPrivate is the host key, for the tests that look for it in logs.
	hostPrivate ed25519.PrivateKey
	// served closes when Serve returns; serveErr is valid after that.
	served   <-chan struct{}
	serveErr error
}

func newHostKey(t *testing.T) ssh.Signer {
	t.Helper()
	signer, _ := newHostKeyPair(t)
	return signer
}

func newHostKeyPair(t *testing.T) (ssh.Signer, ed25519.PrivateKey) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return signer, priv
}

func newEd25519Signer(t *testing.T) ssh.Signer {
	t.Helper()
	return newHostKey(t)
}

// bastionSetup changes what startBastionWith builds; zero values keep the
// defaults (a plain listener, the in-memory echo dialer).
type bastionSetup struct {
	wrapListener                  func(net.Listener) net.Listener
	dialer                        Dialer
	maxPendingHandshakes          int
	maxPendingHandshakesPerSource int
	// authorizer replaces the fake authorizer when set.
	authorizer Authorizer
	// configure changes the server config last, for the limit tests.
	configure func(*Config)
}

// startBastion serves a bastion on 127.0.0.1:0 until the test ends.
func startBastion(t *testing.T, auth *fakeAuthorizer) *harness {
	t.Helper()
	return startBastionWith(t, auth, bastionSetup{})
}

func startBastionWith(t *testing.T, auth *fakeAuthorizer, setup bastionSetup) *harness {
	t.Helper()
	hostKey, hostPrivate := newHostKeyPair(t)
	h := &harness{hostKey: hostKey.PublicKey(), keys: newFakeKeys(), auth: auth, dialer: &fakeDialer{}, reports: &fakeSink{},
		deny: &fakeDeny{}, events: &fakeEvents{}, recheck: &fakeRecheck{}, logs: &lockedBuffer{}, hostPrivate: hostPrivate}
	var dialer Dialer = h.dialer
	if setup.dialer != nil {
		dialer = setup.dialer
	}
	logger := slog.New(slog.NewJSONHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	var authorizer Authorizer = auth
	if setup.authorizer != nil {
		authorizer = setup.authorizer
	}
	cfg := Config{HostKey: hostKey, Keys: h.keys, Authorizer: authorizer, Dialer: dialer, Reports: h.reports, ReportInterval: 10 * time.Millisecond,
		DenyList: h.deny, Events: h.events, Rechecker: h.recheck,
		HandshakeTimeout: 5 * time.Second, AuthorizeTimeout: 2 * time.Second, Logger: logger,
		MaxPendingHandshakes: setup.maxPendingHandshakes, MaxPendingHandshakesPerSource: setup.maxPendingHandshakesPerSource}
	if setup.configure != nil {
		setup.configure(&cfg)
	}
	server, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	h.server = server
	var ln net.Listener
	ln, err = net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h.addr = ln.Addr().String()
	if setup.wrapListener != nil {
		ln = setup.wrapListener(ln)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	h.served = done
	go func() {
		h.serveErr = server.Serve(ctx, ln)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		h.dialer.closeBackends()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("Serve did not return after cancel")
		}
	})
	return h
}

func (h *harness) clientConfig(auth ...ssh.AuthMethod) *ssh.ClientConfig {
	return &ssh.ClientConfig{User: testUser, Auth: auth, HostKeyCallback: ssh.FixedHostKey(h.hostKey), Timeout: 5 * time.Second}
}

func (h *harness) dial(t *testing.T, cfg *ssh.ClientConfig) (*ssh.Client, error) {
	t.Helper()
	client, err := ssh.Dial("tcp", h.addr, cfg)
	if err == nil {
		t.Cleanup(func() { _ = client.Close() })
	}
	return client, err
}

// login registers signer under keyID and returns a logged-in client.
func (h *harness) login(t *testing.T, signer ssh.Signer, keyID string) *ssh.Client {
	t.Helper()
	h.keys.register(t, signer.PublicKey(), keyID)
	client, err := h.dial(t, h.clientConfig(ssh.PublicKeys(signer)))
	if err != nil {
		t.Fatalf("login with a registered key: %v", err)
	}
	return client
}

func directTCPIPPayload(host string, port uint32) []byte {
	return ssh.Marshal(struct {
		Host     string
		Port     uint32
		OrigAddr string
		OrigPort uint32
	}{host, port, "127.0.0.1", 50000})
}

func assertOpenRejected(t *testing.T, err error, want ssh.RejectionReason) *ssh.OpenChannelError {
	t.Helper()
	var openErr *ssh.OpenChannelError
	if !errors.As(err, &openErr) {
		t.Fatalf("open: want an open-channel refusal, got %v", err)
	}
	if openErr.Reason != want {
		t.Fatalf("open refused with %v (%q), want %v", openErr.Reason, openErr.Message, want)
	}
	return openErr
}

// echoRoundTrip writes msg on ch and expects it back.
func echoRoundTrip(t *testing.T, ch io.ReadWriter, msg string) {
	t.Helper()
	if _, err := ch.Write([]byte(msg)); err != nil {
		t.Fatalf("write: %v", err)
	}
	buf := make([]byte, len(msg))
	if _, err := io.ReadFull(ch, buf); err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(buf) != msg {
		t.Fatalf("echo = %q, want %q", buf, msg)
	}
}
