package cpclient

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"net/http"
	"net/netip"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/excalibase/provisioning-poc/internal/sshbastion"
)

// The client and the server together: a deny-list with one bad row still
// bans the address beside it, the bad row is counted, and no pull fails, so
// the feed goes on (review of PR 1002, item 1).
func TestABadDenyRowDoesNotStopTheBanBesideIt(t *testing.T) {
	cp, srv := newControlPlane(t)
	expires := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	cp.answer(pathDenyList, jsonAnswer(http.StatusOK, `{"cursor":"7","snapshot":true,"entries":[`+
		`{"cidr":"10.0.0.1/8","expiresAt":"`+expires+`"},{"cidr":"127.0.0.1/32","expiresAt":"`+expires+`"}]}`))
	server := newServerOver(t, newTestClient(t, srv, nil))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- server.Serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		<-served
	})
	waitFor(t, "the bad row counted", func() bool { return server.Stats().MalformedDenyEntries >= 1 })
	if got := server.Stats().FailedDenyPulls; got != 0 {
		t.Fatalf("%d deny-list pulls failed on one bad row", got)
	}
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	waitFor(t, "the banned address dropped", func() bool { return server.Stats().BannedConnections == 1 })
}

func newServerOver(t *testing.T, client *Client) *sshbastion.Server {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostKey, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	dialer, err := sshbastion.NewServiceDialer(sshbastion.ServiceDialerConfig{ServiceCIDRs: []netip.Prefix{netip.MustParsePrefix("10.43.0.0/16")}})
	if err != nil {
		t.Fatal(err)
	}
	server, err := sshbastion.New(sshbastion.Config{HostKey: hostKey, Keys: NewKeyCache(client, KeyCacheConfig{}), Authorizer: client,
		Dialer: dialer, Reports: client, Rechecker: client, DenyList: client, Events: client})
	if err != nil {
		t.Fatal(err)
	}
	return server
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
