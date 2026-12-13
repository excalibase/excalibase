//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
)

// A Studio session is a sign-in credential: the mover who confirmed a change of address and then signed in
// with the new one holds a session, and the undo must end it together with its listing row.
func TestUndo_EndsTheStudioSessionsTheMoverOpened(t *testing.T) {
	p := newEmailChangeProbe(t)
	ctx := credgen.Unchecked(context.Background())
	p.ask("mail-a", "mail-a-moved@example.test", "hash-mail-a")
	_, err := p.store.ConfirmStudioEmailChange(ctx, "mail-a", "hash-mail-a", "revert-mail-a", p.now)
	p.must(err)
	later := time.Now().Add(time.Hour)
	openSession(t, p.store, "mail-a", "mover-1", "login", later)
	openSession(t, p.store, "mail-a", "mover-2", "oauth-github", later)
	openSession(t, p.store, "mail-b", "other-1", "login", later)

	_, err = p.store.RevertStudioEmailChange(ctx, "revert-mail-a", "unusable", p.now.Add(time.Hour))
	p.must(err)

	if got := p.count(`SELECT count(*) FROM studio_sessions WHERE user_id = 'mail-a'`); got != 0 {
		t.Fatalf("%d listing rows of the mover's sessions survived the undo", got)
	}
	if got := p.count(`SELECT count(*) FROM access_tokens WHERE user_id = 'mail-a' AND scopes = 'session'`); got != 0 {
		t.Fatalf("%d of the mover's session tokens survived the undo", got)
	}
	live, err := p.store.ListStudioSessions(ctx, "mail-a", time.Now())
	p.must(err)
	if len(live) != 0 {
		t.Fatalf("the undone account still lists sessions: %+v", live)
	}
	if got := p.count(`SELECT count(*) FROM studio_sessions WHERE user_id = 'mail-b'`); got != 1 {
		t.Fatalf("another account's session was taken: %d rows", got)
	}
}
