package domain

import (
	"net/netip"
	"regexp"
	"strings"
)

// An SSH tunnel (EXC-966) names its target as host:port. That pair is a
// selector, never an address: it picks one project's database, and the
// address that is dialled comes only from what the platform stored for that
// project. Nothing the client sent is resolved or placed in a dial string.

// SSHDenyReason is why a tunnel open was refused. It is recorded; the client
// is told the same thing for every one of them.
type SSHDenyReason string

const (
	SSHDenyNoSuchTarget      SSHDenyReason = "no_such_target"
	SSHDenyForbidden         SSHDenyReason = "forbidden"
	SSHDenySwitchOff         SSHDenyReason = "switch_off"
	SSHDenyBanned            SSHDenyReason = "banned"
	SSHDenyProjectNotRunning SSHDenyReason = "project_not_running"
	SSHDenyUnavailable       SSHDenyReason = "unavailable"
	// SSHDenyRateLimited is an open over a per-key, per-user, per-project or
	// platform-wide budget; it refuses that key, user or project only.
	SSHDenyRateLimited SSHDenyReason = "rate_limited"
	// SSHDenyKeySuspended is a key a bastion suspended for churn; only that key.
	SSHDenyKeySuspended SSHDenyReason = "key_suspended"
)

// SSHEngine is what answers on a forwarded port.
type SSHEngine string

const (
	SSHEnginePostgres   SSHEngine = "postgres"
	SSHEngineMySQL      SSHEngine = "mysql"
	SSHEngineDocumentDB SSHEngine = "documentdb"
)

// The canonical in-cluster ports. A tunnel never uses a project's public port,
// so it works for a project that has none.
const (
	SSHPortPostgres   = 5432
	SSHPortMySQL      = 3306
	SSHPortDocumentDB = 10260

	maxSSHTargetHostBytes = 255
	clusterServiceSuffix  = ".svc.cluster.local"
)

// sshTargetProjectID is the exact shape of a generated database id. The
// generic DNS-label check is not enough here.
var sshTargetProjectID = regexp.MustCompile(`^proj-[a-z0-9]{10}$`)

// sshClusterLabel is a stored namespace or object name that may go into an
// in-cluster address: one DNS label, so it can add no dot, port or path.
var sshClusterLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// SSHTargetSelector is the project and canonical port a client asked for.
type SSHTargetSelector struct {
	ProjectID string
	Port      int
}

// SSHForward is where an allowed tunnel is connected, built from stored names.
type SSHForward struct {
	Engine SSHEngine
	Host   string
	Port   int
}

// SSHDecision is the one answer to a tunnel open: allowed with the address to
// dial, or refused with a reason and no address.
type SSHDecision struct {
	Allow        bool
	Reason       SSHDenyReason
	ProjectID    string
	Engine       SSHEngine
	InternalHost string
	InternalPort int
	KeyID        string
	UserID       string
	Fingerprint  string
}

// SSHTunnelSwitch is a project's own choice about tunnels. Both default to off.
type SSHTunnelSwitch struct {
	Enabled          bool
	IgnoresAllowList bool
}

// IsSSHForwardPort reports whether port is one of the three canonical ports.
func IsSSHForwardPort(port int) bool {
	return port == SSHPortPostgres || port == SSHPortMySQL || port == SSHPortDocumentDB
}

// ResolveSSHTarget reads the client's host and port as a selector. The host
// must be exactly a database id, or that id under the configured suffix (the
// name Studio shows); ASCII letters are folded and nothing else is. An IP
// literal, any other name, a trailing dot, a non-ASCII or control byte and an
// over-long string are all refused. No lookup of the string is ever made.
func ResolveSSHTarget(host string, port int, dbSuffix string) (SSHTargetSelector, bool) {
	if !IsSSHForwardPort(port) || len(host) == 0 || len(host) > maxSSHTargetHostBytes || !isPlainASCII(host) {
		return SSHTargetSelector{}, false
	}
	name := strings.ToLower(host)
	id, rest, dotted := strings.Cut(name, ".")
	if dotted {
		suffix := strings.ToLower(strings.TrimSpace(dbSuffix))
		if suffix == "" || suffix == "." || rest != suffix {
			return SSHTargetSelector{}, false
		}
	}
	if !sshTargetProjectID.MatchString(id) {
		return SSHTargetSelector{}, false
	}
	return SSHTargetSelector{ProjectID: id, Port: port}, true
}

// isPlainASCII is true for printable ASCII only, so no case folding can turn
// another script's letter into one of ours.
func isPlainASCII(text string) bool {
	for i := 0; i < len(text); i++ {
		if text[i] <= ' ' || text[i] >= 0x7f {
			return false
		}
	}
	return true
}

// SSHForwardFor is the explicit (engine, port) table: Postgres 5432 on a
// Postgres or DocumentDB project, the gateway's 10260 on a DocumentDB project,
// MySQL 3306 on a MySQL project, and nothing else. The address is the stored
// service name in the stored namespace; a project whose stored names are
// missing or are not plain labels gets no forward.
func SSHForwardFor(inst *DatabaseInstance, port int) (SSHForward, bool) {
	if inst == nil || inst.NoDatabase || inst.Infra.Validate() != nil ||
		!sshClusterLabel.MatchString(inst.Namespace) {
		return SSHForward{}, false
	}
	engine, service := sshServiceFor(inst, port)
	if service == "" || !sshClusterLabel.MatchString(service) {
		return SSHForward{}, false
	}
	return SSHForward{Engine: engine, Host: service + "." + inst.Namespace + clusterServiceSuffix, Port: port}, true
}

func sshServiceFor(inst *DatabaseInstance, port int) (SSHEngine, string) {
	switch {
	case inst.DBType == PostgreSQL && port == SSHPortPostgres:
		return SSHEnginePostgres, inst.Infra.PostgresService("rw")
	case inst.DBType == PostgreSQL && inst.DocumentDB && port == SSHPortDocumentDB:
		return SSHEngineDocumentDB, inst.Infra.DocumentDBService()
	case inst.DBType == MySQL && port == SSHPortMySQL:
		return SSHEngineMySQL, inst.Infra.MySQLPrimaryService()
	}
	return "", ""
}

// AdmitsAddress reports whether a tunnel from clientIP passes the project's
// allow-list: any address when the project chose any or never chose, only a
// listed one when it chose a list, and none for anything else.
func (l DBSourceAllowList) AdmitsAddress(clientIP string) bool {
	switch l.Access {
	case DBSourceAccessUnset, DBSourceAccessAny:
		return true
	case DBSourceAccessListed:
	default:
		return false
	}
	addr, err := netip.ParseAddr(clientIP)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	for _, source := range l.Sources {
		prefix, err := netip.ParsePrefix(source)
		if err == nil && prefix.Contains(addr) {
			return true
		}
	}
	return false
}
