package pgkeepalive

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
)

var breaks atomic.Uint64

// Breaks counts the times a connection of a pool from OpenDBWithReadLimit broke
// or could not be made (EXC-1447). Two readings that differ say that one did in
// between, whoever's statement it was.
func Breaks() uint64 { return breaks.Load() }

// noteBreak counts err, unless we ended it ourselves: a closed socket, or a
// caller that went away.
func noteBreak(err error) {
	if err != nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, context.Canceled) {
		breaks.Add(1)
	}
}
