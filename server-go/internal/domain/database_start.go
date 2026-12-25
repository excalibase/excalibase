package domain

import "errors"

// Why a single host's new database did not start (EXC-1288). Each is a sentence a customer reads as the
// project's reason.
var (
	ErrDatabaseStartExited  = errors.New("the database did not start: it stopped while starting")
	ErrDatabaseStartLooping = errors.New("the database did not start: it kept restarting")
	ErrDatabaseStartStalled = errors.New("the database did not start: it showed no progress for 3 minutes")
	ErrDatabaseStartTooSlow = errors.New("the database was not ready after 10 minutes")
)

// DatabaseStartFailures are the sentences above.
var DatabaseStartFailures = []error{ErrDatabaseStartExited, ErrDatabaseStartLooping, ErrDatabaseStartStalled, ErrDatabaseStartTooSlow}

// ErrDatabaseDataGone refuses a resume of a database whose container and data are both gone (EXC-1288).
var ErrDatabaseDataGone = errors.New("the database cannot be resumed: its container had been removed and there is no " +
	"data volume to start it from; restore from your backups into a new project")
