// Package mysqlkeepalive gives every MySQL connection of the platform the same
// dead-peer limits the Postgres ones have (EXC-1043): a server that vanished
// without closing its socket is given up on within 25 seconds, not after the
// kernel's 16 minutes of retransmits or two hours of idle keepalive.
//
// The numbers equal pgkeepalive's: probes after 10 s idle, 5 s apart, 3 of
// them; TCP_USER_TIMEOUT of Idle + Count*Interval for bytes in flight.
package mysqlkeepalive

import (
	"context"
	"net"
	"time"

	"github.com/go-sql-driver/mysql"
)

// DialName is the network name every MySQL config of the platform sets as
// its Net; the address stays the server's host:port.
const DialName = "excalibase-deadpeer"

// The keepalive numbers, the same as pgkeepalive's.
const (
	Idle     = 10 * time.Second
	Interval = 5 * time.Second
	Count    = 3
)

// UnackedTimeout is how long sent bytes may stay unacknowledged before the
// socket gives up (Linux TCP_USER_TIMEOUT).
const UnackedTimeout = Idle + Count*Interval

func init() {
	mysql.RegisterDialContext(DialName, dial)
}

func dial(ctx context.Context, addr string) (net.Conn, error) {
	d := net.Dialer{
		KeepAliveConfig: net.KeepAliveConfig{Enable: true, Idle: Idle, Interval: Interval, Count: Count},
		Control:         limitUnacked,
	}
	return d.DialContext(ctx, "tcp", addr)
}
