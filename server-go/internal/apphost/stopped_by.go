package apphost

import "errors"

// StoppedBy is who stopped an app. The stop writes it with the status, so a release never has to guess (EXC-1441).
type StoppedBy string

const (
	StopByOwner      StoppedBy = "owner"
	StopBySuspension StoppedBy = "suspension"
	StopByCrashGuard StoppedBy = "crash-guard"
	StopByCodeCheck  StoppedBy = "code-check"
	StopByCredit     StoppedBy = "credit"
	StopByDeletion   StoppedBy = "deletion"
)

// releaseStarts says for each stopper whether a release that owes the app a start still makes it. The empty name is a
// stop of a server older than this one. A name that is not here is left alone: TestEveryStopperHasAnAnswer is red then.
var releaseStarts = map[StoppedBy]bool{
	"":               true,
	StopBySuspension: true,
	StopByCrashGuard: true, // the crash may be our fault: only the release's own count gives an app up
	StopByDeletion:   true, // a project that is going is refused by its own status
	StopByOwner:      false,
	StopByCodeCheck:  false,
	StopByCredit:     false, // credit starts it itself
}

// ErrStoppedByAnother is a release's start of an app somebody stopped who alone may start it: nothing is owed.
var ErrStoppedByAnother = errors.New("not started: it was stopped for another reason than the suspension")

// LeftAlone says that the app is stopped and a release must not start it.
func (a *App) LeftAlone() bool {
	return (a.Status == StatusStopped || a.Status == StatusPausing) && (a.LeftForOwner || !releaseStarts[a.StoppedBy])
}
