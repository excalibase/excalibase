package service

import (
	"strings"
	"testing"
)

// 100 files are 1.6 GiB waiting for upload, far over the mark.
func behindLab(t *testing.T, archiver string) *guardLab {
	t.Helper()
	lab := newGuardLab(t)
	lab.disk.availableKiB, lab.disk.waiting, lab.disk.archiver = kib(0.3), 100, archiver
	lab.looks(1)
	lab.wantHeld(true)
	return lab
}

func (l *guardLab) oursToFix() bool {
	l.t.Helper()
	state, _ := l.held()
	return state.Uploads
}

func TestUploadsAreOursToFixOnlyWhenTheyReallyFail(t *testing.T) {
	for name, tc := range map[string]struct {
		archiver string
		ours     bool
	}{
		"uploading, behind heavy writing":            {"4|0|f", false},
		"a failure among uploads that go through":    {"20|7|t", false},
		"nothing for a minute, but no failure":       {"90|0|f", false},
		"failing for over a minute":                  {"90|3|t", true},
		"nothing uploaded for five minutes":          {"300|0|f", true},
		"never uploaded and failing":                 {"-1|12|t", true},
		"statistics lost in a crash: cannot be told": {"-1|0|f", false},
		"one failure since the restart":              {"-1|1|t", false},
		"no answer":                                  {"", false},
		"unreadable answer":                          {"psql: error", false},
	} {
		t.Run(name, func(t *testing.T) {
			lab := behindLab(t, tc.archiver)
			if got := lab.oursToFix(); got != tc.ours {
				t.Fatalf("classed as our uploads: %v, want %v", got, tc.ours)
			}
			if got := lab.notices.last().uploads; got != tc.ours {
				t.Fatalf("owners told uploads %v", got)
			}
		})
	}
}

// The class is read again while the database is short of room, also after it was given its gigabyte.
func TestTheClassOfAHoldIsReadAgain(t *testing.T) {
	lab := behindLab(t, "900|40|t")
	lab.disk.archiver = "2|40|f"
	lab.looks(2)
	if lab.oursToFix() || lab.notices.last().uploads {
		t.Fatalf("still ours after the uploads went through: %+v", lab.notices.last())
	}
	if !strings.Contains(strings.Join(lab.mock.Calls, " "), "ExecInPod") || len(lab.alerts.GetActiveAlertsForProject("")) != 0 {
		t.Fatalf("staff alerts %+v", lab.alerts.GetActiveAlertsForProject(""))
	}
	lab.disk.archiver = "400|41|t"
	lab.looks(1)
	if !lab.oursToFix() || !lab.notices.last().uploads {
		t.Fatalf("uploads that stopped are not ours: %+v", lab.notices.last())
	}
}

// A look that cannot ask keeps what was known.
func TestAnUnansweredQuestionKeepsTheClass(t *testing.T) {
	lab := behindLab(t, "900|40|t")
	lab.disk.archiver = ""
	lab.looks(2)
	if !lab.oursToFix() {
		t.Fatal("the class changed on no answer")
	}
}

// Once the files are gone and there is room, the hold ends by itself: no second mail asks to delete.
func TestTheClassStaysWhileTheRoomComesBack(t *testing.T) {
	lab := behindLab(t, "900|40|t")
	lab.disk.availableKiB, lab.disk.waiting, lab.disk.archiver = kib(3), 0, "1|40|f"
	lab.looks(2)
	if !lab.oursToFix() {
		t.Fatal("classed again on a disk that has room")
	}
}

func TestNothingIsAskedOfTheArchiverWithFewFilesWaiting(t *testing.T) {
	lab := newGuardLab(t)
	lab.disk.availableKiB, lab.disk.waiting = kib(0.3), 3
	lab.looks(2)
	if got := strings.Join(lab.mock.ExecCommands, " "); strings.Contains(got, "pg_stat_archiver") {
		t.Fatalf("asked: %s", got)
	}
}
