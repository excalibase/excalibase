package sshbastion

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

const waitLimit = 5 * time.Second

func withLimits(configure func(*Config)) bastionSetup {
	return bastionSetup{configure: configure}
}

// closedSoon reports whether the server ended the client's connection.
func closedSoon(client *ssh.Client) bool {
	done := make(chan struct{})
	go func() {
		_ = client.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(waitLimit):
		return false
	}
}

func openForwardChannel(client *ssh.Client) (ssh.Channel, error) {
	ch, reqs, err := client.OpenChannel(channelDirectTCPIP, directTCPIPPayload(testProjectHost, testProjectPort))
	if err != nil {
		return nil, err
	}
	go ssh.DiscardRequests(reqs)
	return ch, nil
}

func mustForward(t *testing.T, client *ssh.Client) ssh.Channel {
	t.Helper()
	ch, err := openForwardChannel(client)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = ch.Close() })
	echoRoundTrip(t, ch, "ping")
	return ch
}

// eventually polls cond for up to waitLimit.
func eventually(cond func() bool) bool {
	deadline := time.Now().Add(waitLimit)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

func TestAcceptsPastTheSourceRateAreDropped(t *testing.T) {
	h := startBastionWith(t, allowAll(), withLimits(func(c *Config) { c.AcceptPerSecond, c.AcceptBurst = 0.001, 2 }))
	signer := newEd25519Signer(t)
	h.login(t, signer, keyIDA)
	h.login(t, signer, keyIDA)
	if _, err := h.dial(t, h.clientConfig(ssh.PublicKeys(signer))); err == nil {
		t.Fatal("a connection past the burst was served")
	}
	if h.server.Stats().DroppedConnections != 1 {
		t.Fatalf("dropped = %d", h.server.Stats().DroppedConnections)
	}
}

func TestConnectionsPastTheTotalCapAreDropped(t *testing.T) {
	h := startBastionWith(t, allowAll(), withLimits(func(c *Config) { c.MaxConnections = 1 }))
	signer := newEd25519Signer(t)
	first := h.login(t, signer, keyIDA)
	if _, err := h.dial(t, h.clientConfig(ssh.PublicKeys(signer))); err == nil {
		t.Fatal("a connection past the total cap was served")
	}
	_ = first.Close()
	if !eventually(func() bool { _, err := h.dial(t, h.clientConfig(ssh.PublicKeys(signer))); return err == nil }) {
		t.Fatal("the slot did not come back after the first connection closed")
	}
}

func TestLoggedInConnectionsPerSourceAreCapped(t *testing.T) {
	h := startBastionWith(t, allowAll(), withLimits(func(c *Config) { c.MaxConnectionsPerSource = 1 }))
	first := h.login(t, newEd25519Signer(t), keyIDA)
	second := h.login(t, newEd25519Signer(t), keyIDB)
	if !closedSoon(second) {
		t.Fatal("a second logged-in connection from one source stayed open")
	}
	mustForward(t, first)
	if h.server.Stats().RefusedConnections != 1 {
		t.Fatalf("refused connections = %d", h.server.Stats().RefusedConnections)
	}
}

func TestConnectionsPerKeyAreCappedAndOtherKeysAreNot(t *testing.T) {
	h := startBastionWith(t, allowAll(), withLimits(func(c *Config) { c.MaxConnectionsPerKey = 1 }))
	signer := newEd25519Signer(t)
	first := h.login(t, signer, keyIDA)
	again := h.login(t, signer, keyIDA)
	if !closedSoon(again) {
		t.Fatal("a second connection with one key stayed open")
	}
	other := h.login(t, newEd25519Signer(t), keyIDB)
	mustForward(t, other)
	mustForward(t, first)
	_ = first.Close()
	if !eventually(func() bool {
		client, err := h.dial(t, h.clientConfig(ssh.PublicKeys(signer)))
		if err != nil {
			return false
		}
		_, err = openForwardChannel(client)
		return err == nil
	}) {
		t.Fatal("the key's slot did not come back")
	}
}

func TestChannelsPerConnectionAreCappedBeforeTheControlPlane(t *testing.T) {
	h := startBastionWith(t, allowAll(), withLimits(func(c *Config) { c.MaxChannelsPerConnection = 1 }))
	client := h.login(t, newEd25519Signer(t), keyIDA)
	first := mustForward(t, client)
	_, err := openForwardChannel(client)
	assertOpenRejected(t, err, ssh.ResourceShortage)
	calls := len(h.auth.recorded())
	if calls != 1 {
		t.Fatalf("authorize calls = %d: a channel over the cap reached the control plane", calls)
	}
	_ = first.Close()
	if !eventually(func() bool { _, err := openForwardChannel(client); return err == nil }) {
		t.Fatal("the channel slot did not come back")
	}
}

// A refusal by the global cap leaves the connection's own count untouched,
// and a closed channel gives its global slot back.
func TestChannelsAcrossConnectionsAreCapped(t *testing.T) {
	h := startBastionWith(t, allowAll(), withLimits(func(c *Config) { c.MaxChannels, c.MaxChannelsPerConnection = 1, 1 }))
	held := mustForward(t, h.login(t, newEd25519Signer(t), keyIDA))
	other := h.login(t, newEd25519Signer(t), keyIDB)
	_, err := openForwardChannel(other)
	assertOpenRejected(t, err, ssh.ResourceShortage)
	_ = held.Close()
	if !eventually(func() bool { _, err := openForwardChannel(other); return err == nil }) {
		t.Fatal("the other connection could not open after the global slot came back")
	}
}

// userAuthorizer grants each key its own user and project.
type userAuthorizer struct {
	mu     sync.Mutex
	grants map[string]Grant
}

func (a *userAuthorizer) Authorize(_ context.Context, req AuthorizeRequest) (Grant, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	grant, ok := a.grants[req.KeyID]
	if !ok {
		return Grant{Reason: "forbidden"}, nil
	}
	return grant, nil
}

func grantFor(user, project string) Grant {
	return Grant{Allow: true, SessionID: sessionIDFor(user), UserID: user, ProjectID: project, Engine: "postgres",
		InternalHost: project + "-rw." + project + ".svc", InternalPort: testProjectPort}
}

// sessionIDFor is a well-formed session id of its own for each user.
func sessionIDFor(user string) string {
	sum := sha256.Sum256([]byte(user))
	return "sshs_" + hex.EncodeToString(sum[:16])
}

func startUserBastion(t *testing.T, grants map[string]Grant, configure func(*Config)) *harness {
	t.Helper()
	h := startBastionWith(t, &fakeAuthorizer{}, withLimits(func(c *Config) {
		c.Authorizer = &userAuthorizer{grants: grants}
		configure(c)
	}))
	return h
}

const keyIDC = "sshk_cccccccccccccccccccccccccccccccc"

func TestChannelsPerUserAreCappedAcrossConnections(t *testing.T) {
	h := startUserBastion(t, map[string]Grant{
		keyIDA: grantFor("user-1", "proj-aaaaaaaaaa"),
		keyIDB: grantFor("user-1", "proj-bbbbbbbbbb"),
		keyIDC: grantFor("user-2", "proj-bbbbbbbbbb"),
	}, func(c *Config) { c.MaxChannelsPerUser = 1 })
	mustForward(t, h.login(t, newEd25519Signer(t), keyIDA))
	_, err := openForwardChannel(h.login(t, newEd25519Signer(t), keyIDB))
	assertOpenRejected(t, err, ssh.ResourceShortage)
	mustForward(t, h.login(t, newEd25519Signer(t), keyIDC))
}

func TestChannelsPerProjectAreCappedAcrossUsers(t *testing.T) {
	h := startUserBastion(t, map[string]Grant{
		keyIDA: grantFor("user-1", "proj-aaaaaaaaaa"),
		keyIDB: grantFor("user-2", "proj-aaaaaaaaaa"),
		keyIDC: grantFor("user-3", "proj-cccccccccc"),
	}, func(c *Config) { c.MaxChannelsPerProject = 1 })
	mustForward(t, h.login(t, newEd25519Signer(t), keyIDA))
	_, err := openForwardChannel(h.login(t, newEd25519Signer(t), keyIDB))
	assertOpenRejected(t, err, ssh.ResourceShortage)
	mustForward(t, h.login(t, newEd25519Signer(t), keyIDC))
}

// A refused open never dials and never leaves a slot taken.
func TestAChannelRefusedForItsUserLeavesNoSlotBehind(t *testing.T) {
	h := startUserBastion(t, map[string]Grant{
		keyIDA: grantFor("user-1", "proj-aaaaaaaaaa"),
		keyIDB: grantFor("user-1", "proj-aaaaaaaaaa"),
	}, func(c *Config) { c.MaxChannelsPerUser = 1 })
	client := h.login(t, newEd25519Signer(t), keyIDA)
	held := mustForward(t, client)
	other := h.login(t, newEd25519Signer(t), keyIDB)
	for range 3 {
		_, err := openForwardChannel(other)
		assertOpenRejected(t, err, ssh.ResourceShortage)
	}
	dials := h.dialer.dialCount()
	if dials != 1 {
		t.Fatalf("dials = %d", dials)
	}
	_ = held.Close()
	if !eventually(func() bool { _, err := openForwardChannel(other); return err == nil }) {
		t.Fatal("the user's slot did not come back")
	}
}

// freezable stops delivering bytes to the client once frozen, as a client
// whose network went away does.
type freezable struct {
	net.Conn
	mu     sync.Mutex
	frozen chan struct{}
	closed chan struct{}
	once   sync.Once
}

func (f *freezable) freeze() {
	f.mu.Lock()
	defer f.mu.Unlock()
	select {
	case <-f.frozen:
	default:
		close(f.frozen)
	}
}

func (f *freezable) Read(p []byte) (int, error) {
	select {
	case <-f.frozen:
		<-f.closed
		return 0, io.EOF
	default:
		return f.Conn.Read(p)
	}
}

func (f *freezable) Close() error {
	f.once.Do(func() { close(f.closed) })
	return f.Conn.Close()
}

func TestAClientThatStopsAnsweringKeepalivesIsClosed(t *testing.T) {
	h := startBastionWith(t, allowAll(), withLimits(func(c *Config) {
		c.KeepaliveInterval, c.KeepaliveMaxMissed = 50*time.Millisecond, 3
	}))
	signer := newEd25519Signer(t)
	h.keys.register(t, signer.PublicKey(), keyIDA)
	raw, err := net.Dial("tcp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	conn := &freezable{Conn: raw, frozen: make(chan struct{}), closed: make(chan struct{})}
	t.Cleanup(func() { _ = conn.Close() })
	sconn, chans, reqs, err := ssh.NewClientConn(conn, h.addr, h.clientConfig(ssh.PublicKeys(signer)))
	if err != nil {
		t.Fatal(err)
	}
	client := ssh.NewClient(sconn, chans, reqs)
	time.Sleep(300 * time.Millisecond)
	if h.server.Stats().KeepaliveClosed != 0 {
		t.Fatal("a client that answers keepalives was closed")
	}
	mustForward(t, client)
	conn.freeze()
	if !eventually(func() bool { return h.server.Stats().KeepaliveClosed == 1 }) {
		t.Fatal("a silent client was not closed after its missed keepalives")
	}
	if !eventually(func() bool { return h.server.slots.count(slotAllConnections) == 0 }) {
		t.Fatal("the silent client's connection still holds its slot")
	}
}

func TestAForwardWithNoTrafficIsClosedAndABusyOneIsNot(t *testing.T) {
	const idle = 200 * time.Millisecond
	h := startBastionWith(t, allowAll(), withLimits(func(c *Config) { c.ForwardIdleTimeout = idle }))
	client := h.login(t, newEd25519Signer(t), keyIDA)
	busy := mustForward(t, client)
	quiet := mustForward(t, client)
	quietClosed := make(chan error, 1)
	go func() {
		_, err := quiet.Read(make([]byte, 1))
		quietClosed <- err
	}()
	stop := time.Now().Add(4 * idle)
	for time.Now().Before(stop) {
		echoRoundTrip(t, busy, "k")
		time.Sleep(idle / 4)
	}
	select {
	case err := <-quietClosed:
		if !errors.Is(err, io.EOF) {
			t.Fatalf("the quiet forward ended with %v", err)
		}
	case <-time.After(waitLimit):
		t.Fatal("a forward with no traffic stayed open")
	}
	echoRoundTrip(t, busy, "still here")
	if h.server.Stats().IdleClosed != 1 {
		t.Fatalf("idle closed = %d", h.server.Stats().IdleClosed)
	}
}

// A connection dropped at the pending cap gives back the connection slot it
// took on the way in.
func TestADroppedConnectionGivesBackItsConnectionSlot(t *testing.T) {
	h := startBastionWith(t, allowAll(), bastionSetup{maxPendingHandshakes: 1})
	pending, err := net.Dial("tcp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	if !readBanner(t, pending) {
		t.Fatal("the first connection got no banner")
	}
	for range 3 {
		over, err := net.Dial("tcp", h.addr)
		if err != nil {
			t.Fatal(err)
		}
		if readBanner(t, over) {
			t.Fatal("a connection over the pending cap was served")
		}
		_ = over.Close()
	}
	got := h.server.slots.count(slotAllConnections)
	if got != 1 {
		t.Fatalf("connection slots held = %d with one connection open", got)
	}
	_ = pending.Close()
	if !eventually(func() bool { return h.server.slots.count(slotAllConnections) == 0 }) {
		t.Fatal("the connection slot was not given back")
	}
}

// Past the early-drop start, a handshake is dropped once the draw falls under
// the drop chance, before the hard cap is reached.
func TestPendingHandshakesPastTheDropStartAreShedEarly(t *testing.T) {
	h := startBastionWith(t, allowAll(), bastionSetup{maxPendingHandshakes: 10, maxPendingHandshakesPerSource: 10,
		configure: func(c *Config) { c.PendingDropStart, c.draw = 1, func() float64 { return 0 } }})
	for i := range 2 {
		conn, err := net.Dial("tcp", h.addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		if !readBanner(t, conn) {
			t.Fatalf("pending handshake %d at or below the drop start was not served", i+1)
		}
	}
	over, err := net.Dial("tcp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer over.Close()
	if readBanner(t, over) {
		t.Fatal("a handshake past the drop start was served with a zero draw")
	}
}
