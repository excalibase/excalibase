package sshbastion

import (
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// The client's host string is never logged: only the resolved project id or
// a reason code is.
func TestLogsNeverCarryTheClientHostString(t *testing.T) {
	const marker = "proj-zzzzzzzzzz.db.log-marker.example"
	for name, auth := range map[string]*fakeAuthorizer{"allowed": allowAll(), "refused": {grant: Grant{Reason: "forbidden"}}} {
		t.Run(name, func(t *testing.T) {
			h := startBastion(t, auth)
			client := h.login(t, newEd25519Signer(t), keyIDA)
			if ch, reqs, err := client.OpenChannel("direct-tcpip", directTCPIPPayload(marker, testProjectPort)); err == nil {
				go ssh.DiscardRequests(reqs)
				echoRoundTrip(t, ch, "x")
				_ = ch.Close()
			}
			_, _, _ = client.OpenChannel("session", nil)
			_ = client.Close()
			logs := h.logs.String()
			if !strings.Contains(logs, keyIDA) {
				t.Fatalf("the open was not logged at all: %s", logs)
			}
			if strings.Contains(logs, "log-marker") {
				t.Fatalf("a log line carries the client's host string: %s", logs)
			}
		})
	}
}
