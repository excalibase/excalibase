// Package sshbastion is the forwarding-only SSH server behind EXC-966: it
// carries direct-tcpip channels to an address the control plane chose and
// nothing else. There is no shell, no exec and no process to start.
package sshbastion

import (
	"context"
	"net"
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

// Rechecker asks the control plane about live sessions again and returns the
// ids to close.
type Rechecker interface {
	Recheck(ctx context.Context, sessionIDs []string) ([]string, error)
}
