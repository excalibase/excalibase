// Package sshbastion is the forwarding-only SSH server behind EXC-966: it
// carries direct-tcpip channels to an address the control plane chose and
// nothing else. There is no shell, no exec and no process to start.
package sshbastion

import (
	"context"
	"net"
	"time"
)

// KeyDirectory answers from the bastion's local copy of active keys: the key
// id registered for a SHA256 fingerprint, or false for an unknown, revoked or
// expired key.
type KeyDirectory interface {
	KeyIDFor(fingerprint string) (string, bool)
}

// AuthorizeRequest is one channel open as the control plane sees it. Host and
// Port are the client's selector, never an address to dial.
type AuthorizeRequest struct {
	KeyID    string
	Host     string
	Port     int
	ClientIP string
}

// Grant is the control plane's answer to one open. Only an allowed grant
// carries an address.
type Grant struct {
	Allow        bool
	Reason       string
	SessionID    string
	UserID       string
	ProjectID    string
	Engine       string
	InternalHost string
	InternalPort int
}

// Authorizer decides each channel open from live state. An error refuses the
// open (fail closed).
type Authorizer interface {
	Authorize(ctx context.Context, req AuthorizeRequest) (Grant, error)
}

// Dialer connects an allowed grant to its database.
type Dialer interface {
	Dial(ctx context.Context, grant Grant) (net.Conn, error)
}

// DenyEntry is one banned source network. An entry whose expiry has passed
// lifts the ban.
type DenyEntry struct {
	CIDR      string
	ExpiresAt time.Time
}

// DenyPage answers one deny-list pull. A snapshot replaces the whole copy;
// otherwise the entries are changes to apply in order. Cursor is the next
// pull's after.
type DenyPage struct {
	Cursor   string
	Snapshot bool
	Entries  []DenyEntry
}

// DenySource is the control plane's /internal/ssh/denylist: the addresses
// banned from this port after failed logins, decided there from the failures
// every replica reports.
type DenySource interface {
	DenyAfter(ctx context.Context, after string) (DenyPage, error)
}

// EventReport counts one outcome from one address in one minute: a
// connection that ended without logging in, or a key suspended for churn.
type EventReport struct {
	At          time.Time
	Outcome     string
	Reason      string
	KeyID       string
	Fingerprint string
	ClientIP    string
	Count       int
}

// EventSink delivers events to the control plane's /internal/ssh/report.
type EventSink interface {
	SendEvents(ctx context.Context, events []EventReport) error
}

// Rechecker is the control plane's /internal/ssh/recheck: it decides each
// live session again from live state and names the ones to close. An error is
// a missed recheck.
type Rechecker interface {
	Recheck(ctx context.Context, sessionIDs []string) ([]string, error)
}
