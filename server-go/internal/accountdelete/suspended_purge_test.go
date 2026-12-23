package accountdelete

import (
	"strings"
	"testing"
)

// EXC-1134: a held account is waiting, not failing, and the admin is told what holds it.
func TestASuspendedAccountsPurgeIsAWait(t *testing.T) {
	if !purgeWaits(ErrSuspended) {
		t.Fatal("a held account would be counted as a failed purge")
	}
}

func TestTheSuspensionBlockerSaysWhatEndsIt(t *testing.T) {
	blocker := Blocker{Kind: BlockerSuspension}
	if !strings.Contains(blocker.Reason(), "suspension is lifted") || blocker.Label() != "the account's suspension" {
		t.Fatalf("%q: %q", blocker.Label(), blocker.Reason())
	}
}

func TestTheHolderNoticeNamesNoSuspension(t *testing.T) {
	notice := holderNotice([]Blocker{{Kind: BlockerSuspension}})
	if len(notice.Projects) != 0 || len(notice.Orgs) != 0 {
		t.Fatalf("%+v", notice)
	}
}
