package duework

import (
	"testing"
	"time"
)

func TestLongCopiesAreShared(t *testing.T) {
	var l longCopies
	at := time.Now()
	enter := func(org string, want bool) func() {
		t.Helper()
		leave, why := l.enter(org, at)
		if (leave != nil) != want || (why == "") != want {
			t.Fatalf("%s: a place %v, want %v (%s)", org, leave != nil, want, why)
		}
		return leave
	}
	leave := enter("big", true)
	enter("big", false) // one for each organization
	other := enter("big2", true)
	enter("small", false) // all taken
	leave()
	enter("big", false)           // somebody else waits
	enter("small", true)()        // and is next
	enter("big", true)()          // nobody waits any more: no rest
	enter("big", true)()          // alone it goes on at once
	leave = enter("big", true)    // and again
	enter("gone", false)          // refused, and never comes again: it went to another server
	leave()                       //
	enter("big", false)           // for a moment
	at = time.Now().Add(longRest) // then its place is free for all
	enter("big", true)()
	other()
}
