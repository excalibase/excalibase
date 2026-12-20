// Package pgkeepalive holds the one set of keepalive numbers every platform
// database connection uses, so that a peer that vanished without closing its
// socket (node crash, power loss, a dropped network) is noticed within 25
// seconds instead of the OS default of two hours.
//
// The numbers are the ones excalibase#1069 chose for the pools: idle 10s, then
// 3 probes 5s apart.
package pgkeepalive

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
)

// The keepalive numbers.
const (
	Idle     = 10 * time.Second
	Interval = 5 * time.Second
	Count    = 3
)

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

// Dialer is a lib/pq dialer whose sockets probe an idle server with the same
// numbers, so a client notices a dead server as soon as the server would notice
// a dead client. Options only reach the server's side of the socket.
type Dialer struct{}

func (Dialer) netDialer(timeout time.Duration) *net.Dialer {
	return &net.Dialer{Timeout: timeout, KeepAliveConfig: net.KeepAliveConfig{Enable: true, Idle: Idle, Interval: Interval, Count: Count}}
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
