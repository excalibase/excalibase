// Package sshtunnel is the control plane's side of the SSH bastion (EXC-966):
// it answers each tunnel open from live state, writes the opened session row in
// the same call, rechecks live tunnels and takes the bastion's reports.
package sshtunnel

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const sessionIDPrefix = "sshs_"

var sessionIDPattern = regexp.MustCompile(`^sshs_[0-9a-f]{32}$`)

// NewSessionID is "sshs_" and 16 random bytes in hex.
func NewSessionID() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("make ssh session id: %w", err)
	}
	return sessionIDPrefix + hex.EncodeToString(raw), nil
}

// ValidSessionID says whether id has the exact shape NewSessionID makes.
func ValidSessionID(id string) bool { return sessionIDPattern.MatchString(id) }

// Session is one allowed open, as written when it is allowed.
type Session struct {
	ID          string
	KeyID       string
	Fingerprint string
	UserID      string
	ProjectID   string
	Engine      domain.SSHEngine
	Port        int
	ClientIP    string
}

// SessionState is a stored session as a recheck reads it.
type SessionState struct {
	Session
	Closed bool
}

// Close is the bastion's report that a tunnel ended.
type Close struct {
	SessionID string
	BytesIn   int64
	BytesOut  int64
	Reason    string
}

// Outcomes an auth event records.
const (
	// OutcomeOpenRefused is a channel open the control plane refused.
	OutcomeOpenRefused = "open_refused"
	// OutcomeAuthFailed is a connection that ended without authenticating.
	OutcomeAuthFailed = "auth_failed"
	// OutcomePreAuthRefused is a connection the bastion dropped before any
	// key was tried: over a per-address or global cap, or too slow.
	OutcomePreAuthRefused = "preauth_refused"
	// OutcomeKeyChurn is a key the bastion suspended for opening and closing
	// forwards too fast: that key only, never its user.
	OutcomeKeyChurn = "key_churn"
)

// AuthEvent is a count of one outcome from one address in one minute. The key
// and user are known only for a refused open.
type AuthEvent struct {
	At          time.Time
	Outcome     string
	Reason      string
	KeyID       string
	UserID      string
	Fingerprint string
	ClientIP    string
	Count       int
}

// Store keeps sessions and auth events.
type Store interface {
	// OpenSession writes the opened row and the key's last use in one transaction.
	OpenSession(ctx context.Context, session Session) error
	// Sessions reads the named sessions; an id with no row is left out.
	Sessions(ctx context.Context, ids []string) ([]SessionState, error)
	// OpenSessionsIn reads the sessions that the scope reaches and are not
	// closed, or were closed by a recheck within the last minute, a bounded
	// number of them, oldest first.
	OpenSessionsIn(ctx context.Context, scope Scope) ([]SessionState, error)
	// CloseAndRecord closes the sessions still open and, in the same
	// transaction, records the ones it closed for the long-poll under reason.
	// It returns those ids; a session already closed is left as it was.
	CloseAndRecord(ctx context.Context, closes []Close, reason string) ([]string, error)
	// MarkChecked records that a recheck found these sessions still allowed.
	MarkChecked(ctx context.Context, ids []string) error
	// CloseSessions records closes. The first close wins its time and reason;
	// byte counts only ever grow.
	CloseSessions(ctx context.Context, closes []Close) error
	// RecordAuthEvents stores events while the current minute has fewer than
	// perMinute rows, and adds the attempts the rest count to the overflow.
	RecordAuthEvents(ctx context.Context, events []AuthEvent, perMinute int) (dropped int, err error)
	// SuspendKeys refuses the keys until until; a longer suspension in force is kept.
	SuspendKeys(ctx context.Context, keyIDs []string, until time.Time) error
	// KeySuspended reports a suspension of keyID that has not ended at now.
	KeySuspended(ctx context.Context, keyID string, now time.Time) (bool, error)
}
