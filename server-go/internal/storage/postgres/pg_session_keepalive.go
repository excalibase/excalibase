package postgres

import (
	"net/url"
	"strings"
)

// keepaliveOptions are the startup options every platform-DB session asks the
// server for, so that Postgres notices a client that vanished without closing
// its socket (node crash, power loss, a dropped network). Without them the
// server waits for the OS default, two hours of silence, before it ends the
// session and frees its advisory (leader) locks. Idle 10s, then 3 probes 5s
// apart, ends a dead peer's session in at most 25s.
const keepaliveOptions = "-c tcp_keepalives_idle=10 -c tcp_keepalives_interval=5 -c tcp_keepalives_count=3"

// withSessionKeepalives returns dsn asking for keepaliveOptions. A URL keeps
// its own options and gains ours. A key=value string that already sets options
// is returned as it is (the driver keeps the last of a repeated key, so adding
// ours would drop theirs), and so is a string that does not parse: the driver
// then reports its own error.
func withSessionKeepalives(dsn string) string {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			return dsn
		}
		q := u.Query()
		q.Set("options", strings.TrimSpace(q.Get("options")+" "+keepaliveOptions))
		u.RawQuery = q.Encode()
		return u.String()
	}
	if strings.Contains(dsn, "options=") {
		return dsn
	}
	return strings.TrimSpace(dsn) + " options='" + keepaliveOptions + "'"
}

// platformDriver is the database/sql driver every platform pool opens.
const platformDriver = "postgres"
