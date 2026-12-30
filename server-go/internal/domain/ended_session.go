package domain

import "time"

// EndedSession is a sign-in of an app user that is over (EXC-1325): access
// tokens carrying its id are refused until ExpiresAt, when they have all expired.
type EndedSession struct {
	ProjectID string
	SessionID string
	ExpiresAt time.Time
}
