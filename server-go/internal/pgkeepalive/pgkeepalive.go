// Package pgkeepalive holds the one set of keepalive numbers every platform
// database connection uses, so that a peer that vanished without closing its
// socket (node crash, power loss, a dropped network) is noticed within 25
// seconds instead of the OS default of two hours.
//
// The numbers are the ones excalibase#1069 chose for the pools: idle 10s, then
// 3 probes 5s apart. Probes only run while nothing sent is waiting for an
// acknowledgement, so the client's sockets also carry UnackedTimeout.
package pgkeepalive

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/lib/pq"
)

// The keepalive numbers.
const (
	Idle     = 10 * time.Second
	Interval = 5 * time.Second
	Count    = 3
)

// UnackedTimeout is how long bytes this side sent may stay unacknowledged
// before the socket gives up (Linux TCP_USER_TIMEOUT). Without it the kernel
// retransmits to a vanished server for about 16 minutes (EXC-1039). It counts
// what the server's kernel has not acknowledged, never how long a statement or
// a lock wait takes. It equals the time the probes take, so a silent server is
// given up on equally soon with a send pending or without.
const UnackedTimeout = Idle + Count*Interval

// Options are the startup options a session asks the server for, so Postgres
// ends the session of a client that vanished and frees its advisory locks.
var Options = fmt.Sprintf("-c tcp_keepalives_idle=%d -c tcp_keepalives_interval=%d -c tcp_keepalives_count=%d",
	int(Idle/time.Second), int(Interval/time.Second), Count)

// WithSession returns dsn asking for Options. A URL keeps its own options and
// gains ours. A key=value string that already sets options is returned as it
// is (the driver keeps the last of a repeated key, so adding ours would drop
// theirs), and so is a string that does not parse: the driver then reports its
// own error.
func WithSession(dsn string) string {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			return dsn
		}
		q := u.Query()
		q.Set("options", strings.TrimSpace(q.Get("options")+" "+Options))
		u.RawQuery = q.Encode()
		return u.String()
	}
	if strings.Contains(dsn, "options=") {
		return dsn
	}
	return strings.TrimSpace(dsn) + " options='" + Options + "'"
}

// OpenDB opens a lib/pq pool to the platform database whose sockets come from
// Dialer. The dsn is used as given; see WithSession.
func OpenDB(dsn string) (*sql.DB, error) {
	connector, err := newConnector(dsn)
	if err != nil {
		return nil, err
	}
	return sql.OpenDB(connector), nil
}

// newConnector is a lib/pq connector that dials through Dialer.
func newConnector(dsn string) (*pq.Connector, error) {
	connector, err := pq.NewConnector(dsn)
	if err != nil {
		return nil, err
	}
	connector.Dialer(Dialer{})
	return connector, nil
}

// Dialer is a lib/pq dialer whose sockets notice a dead server as soon as the
// server would notice a dead client: idle ones by probing it, ones with bytes
// in flight (and ones still connecting) by UnackedTimeout. Options only reach
// the server's side of the socket.
type Dialer struct{}

func (Dialer) netDialer(timeout time.Duration) *net.Dialer {
	return NetDialer(timeout)
}

// Dial implements pq.Dialer.
func (d Dialer) Dial(network, address string) (net.Conn, error) {
	return d.netDialer(0).Dial(network, address)
}

// DialTimeout implements pq.Dialer.
func (d Dialer) DialTimeout(network, address string, timeout time.Duration) (net.Conn, error) {
	return d.netDialer(timeout).Dial(network, address)
}

// DialContext implements pq.DialerContext.
func (d Dialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return d.netDialer(0).DialContext(ctx, network, address)
}
