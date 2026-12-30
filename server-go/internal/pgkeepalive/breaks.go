package pgkeepalive

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
)

var (
	breaks    atomic.Uint64
	lastBreak atomic.Pointer[string]
)

// Breaks counts the times a connection of a pool from OpenDBWithReadLimit broke
// or could not be made (EXC-1447). Two readings that differ say that one did in
// between, whoever's statement it was.
func Breaks() uint64 { return breaks.Load() }

// LastBreak is the error of the latest break, for the log; empty before the first.
// It may name our database's address, so no answer carries it.
func LastBreak() string {
	if text := lastBreak.Load(); text != nil {
		return *text
	}
	return ""
}

// noteBreak counts err, unless we ended it ourselves: a closed socket, or a
// caller that went away.
func noteBreak(err error) {
	if err != nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, context.Canceled) {
		text := err.Error()
		lastBreak.Store(&text)
		breaks.Add(1)
	}
}
