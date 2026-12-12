package domain

import "time"

// StudioSession is what a Studio browser session shows on the account page (EXC-990). ID is random and
// is the only handle a route takes; the token hash stays on the server. Network and Agent are coarse.
type StudioSession struct {
	ID        string     `json:"id"`
	Method    string     `json:"method"`
	Network   string     `json:"network,omitempty"`
	Agent     string     `json:"agent,omitempty"`
	CreatedAt time.Time  `json:"createdAt"`
	LastUsed  *time.Time `json:"lastUsed,omitempty"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	// TokenHash ties the row to its credential, to mark the caller's own session; never serialised.
	TokenHash string `json:"-"`
}

// StudioSessionOrigin is what a sign-in records about itself when it opens a session.
type StudioSessionOrigin struct {
	Method  string
	Network string
	Agent   string
}
