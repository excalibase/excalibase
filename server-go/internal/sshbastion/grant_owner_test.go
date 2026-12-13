package sshbastion

import (
	"testing"

	"golang.org/x/crypto/ssh"
)

// EXC-966: the per-user and per-project channel caps key on the grant's
// owners, so an allow that names no user or no project would put every such
// open under one shared cap. It is refused before any dial (fail closed).
func TestAGrantWithoutAnOwnerIsRefused(t *testing.T) {
	cases := map[string]func(*Grant){
		"no user":    func(g *Grant) { g.UserID = "" },
		"no project": func(g *Grant) { g.ProjectID = "" },
	}
	for name, strip := range cases {
		t.Run(name, func(t *testing.T) {
			auth := allowAll()
			strip(&auth.grant)
			h := startBastion(t, auth)
			client := h.login(t, newEd25519Signer(t), keyIDA)
			_, err := openForwardChannel(client)
			assertOpenRejected(t, err, ssh.Prohibited)
			if h.dialer.dialCount() != 0 {
				t.Fatal("an ownerless grant was dialled")
			}
			if h.server.Stats().RefusedChannels != 1 {
				t.Fatalf("refused channels = %d", h.server.Stats().RefusedChannels)
			}
		})
	}
}
