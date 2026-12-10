package k8s

import (
	"errors"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/pgroles"
	"github.com/excalibase/provisioning-poc/internal/tenantcert"
)

// A tenant database requires TLS for every login that arrives over the
// network (EXC-410). Traffic through the public LoadBalancer is SNATed, so
// Postgres cannot tell an outside client from a platform one and the rule
// applies to both. Only the in-pod loopback trust for the DocumentDB gateway
// stays a host line.
//
// hostssl alone is not enough: CNPG appends "host all all all
// scram-sha-256" after the user rules, and a plaintext login that matches no
// hostssl line would be let in there. The hostnossl reject lines stop it first.

const (
	hbaHost    = "host"
	hbaHostSSL = "hostssl"
)

const watcherRoleName = "cdc_watcher"

// PlatformCertRoles are the roles pg_hba admits by certificate only.
var PlatformCertRoles = tenantcert.PlatformRoles

// plaintextRejects close CNPG's catch-all to unencrypted logins. "all" as a
// database does not match replication, so that needs a line of its own.
var plaintextRejects = []string{
	"hostnossl all all all reject",
	"hostnossl replication all all reject",
}

// ErrClusterHasNoHBA refuses a cluster whose rules were not rendered by us.
var ErrClusterHasNoHBA = errors.New("cluster has no pg_hba rules of ours to change")

// ErrReaderDatabaseName refuses a database name pg_hba cannot hold: the read-only login would be filed and never sign in.
var ErrReaderDatabaseName = errors.New("the database name cannot be written into pg_hba, so the read-only login could not sign in")

func hbaConnectionType(requireTLS bool) string {
	if requireTLS {
		return hbaHostSSL
	}
	return hbaHost
}

// platformCertLogins make the platform's own roles prove themselves with a
// certificate signed by the cluster's client CA, the way CNPG's
// streaming_replica does (EXC-410). The rejects follow so neither a password
// over TLS nor plaintext reaches the operator's catch-all for these roles.
// They are "host" lines, matching TLS and plaintext alike, and the TLS switch
// never rewrites them.
func platformCertLogins() []interface{} {
	lines := make([]interface{}, 0, 3*len(PlatformCertRoles)+1)
	for _, role := range PlatformCertRoles {
		lines = append(lines, certLogin("all", role))
	}
	lines = append(lines, certLogin("replication", watcherRoleName))
	for _, role := range PlatformCertRoles {
		lines = append(lines,
			hbaHost+" all "+role+" all reject",
			hbaHost+" replication "+role+" all reject")
	}
	return lines
}

func certLogin(database, role string) string {
	return hbaHostSSL + " " + database + " " + role + " all cert"
}

func networkLogins(requireTLS bool, database string) []interface{} {
	lines := append(platformCertLogins(), hbaConnectionType(requireTLS)+" all app all scram-sha-256")
	for _, line := range pgroles.ReaderHBA(hbaConnectionType(requireTLS), database) {
		lines = append(lines, line)
	}
	if requireTLS {
		for _, reject := range plaintextRejects {
			lines = append(lines, reject)
		}
	}
	return lines
}

// isNetworkLogin is a host or hostssl line that is not the loopback trust, not
// a reject (narrowing one to hostssl would let plaintext through it) and not a
// certificate login (cert is only valid on hostssl).
func isNetworkLogin(fields []string) bool {
	if len(fields) < 4 || (fields[0] != hbaHost && fields[0] != hbaHostSSL) {
		return false
	}
	if method := fields[len(fields)-1]; method == "reject" || method == "cert" {
		return false
	}
	address := fields[3]
	return address != "127.0.0.1/32" && address != "::1/128"
}

// SetClusterRequireTLS rewrites the connection type of every network login
// on a CNPG Cluster and adds or drops the plaintext rejects. The operator
// reloads pg_hba without a restart.
func SetClusterRequireTLS(cluster *unstructured.Unstructured, requireTLS bool) error {
	lines, found, err := unstructured.NestedStringSlice(cluster.Object, "spec", "postgresql", "pg_hba")
	if err != nil {
		return err
	}
	if !found || len(lines) == 0 {
		return ErrClusterHasNoHBA
	}
	rewritten := make([]interface{}, 0, len(lines)+len(plaintextRejects))
	for _, line := range lines {
		if slices.Contains(plaintextRejects, line) {
			continue
		}
		fields := strings.Fields(line)
		if isNetworkLogin(fields) {
			fields[0] = hbaConnectionType(requireTLS)
			line = strings.Join(fields, " ")
		}
		rewritten = append(rewritten, line)
	}
	if requireTLS {
		for _, reject := range plaintextRejects {
			rewritten = append(rewritten, reject)
		}
	}
	return unstructured.SetNestedSlice(cluster.Object, rewritten, "spec", "postgresql", "pg_hba")
}

// ClusterRequiresTLS reports whether every network login is hostssl and
// plaintext is rejected before the operator's catch-all.
func ClusterRequiresTLS(cluster *unstructured.Unstructured) bool {
	lines, _, _ := unstructured.NestedStringSlice(cluster.Object, "spec", "postgresql", "pg_hba")
	for _, reject := range plaintextRejects {
		if !slices.Contains(lines, reject) {
			return false
		}
	}
	networkLines := 0
	for _, line := range lines {
		fields := strings.Fields(line)
		if !isNetworkLogin(fields) {
			continue
		}
		networkLines++
		if fields[0] != hbaHostSSL {
			return false
		}
	}
	return networkLines > 0
}

// EnsurePlatformCertLogins rewrites a cluster's pg_hba so every platform role
// has its certificate login and rejects, in the order a new cluster gets them.
// A cluster rendered before a platform role existed (EXC-623) gains its lines;
// one that already has them, or that predates certificate logins altogether,
// is left as it is and reported unchanged.
func EnsurePlatformCertLogins(cluster *unstructured.Unstructured) (bool, error) {
	lines, found, err := unstructured.NestedStringSlice(cluster.Object, "spec", "postgresql", "pg_hba")
	if err != nil {
		return false, err
	}
	if !found || len(lines) == 0 {
		return false, ErrClusterHasNoHBA
	}
	block := platformCertLogins()
	managed := make(map[string]bool, len(block))
	for _, line := range block {
		managed[line.(string)] = true
	}
	rewritten := make([]interface{}, 0, len(lines)+len(block))
	insertAt := -1
	for _, line := range lines {
		if managed[line] {
			if insertAt < 0 {
				insertAt = len(rewritten)
			}
			continue
		}
		rewritten = append(rewritten, line)
	}
	if insertAt < 0 {
		// No platform role logs in by certificate here yet; adding the rejects
		// would lock out logins whose records carry no certificate.
		return false, nil
	}
	rewritten = append(rewritten[:insertAt], append(block, rewritten[insertAt:]...)...)
	if slices.Equal(lines, toStrings(rewritten)) {
		return false, nil
	}
	return true, unstructured.SetNestedSlice(cluster.Object, rewritten, "spec", "postgresql", "pg_hba")
}

func toStrings(values []interface{}) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		out = append(out, value.(string))
	}
	return out
}

// EnsureReaderLogin adds the SELECT-only login's pg_hba lines to a cluster
// rendered before the login existed, right after the app role's password line,
// and reports whether it changed anything (EXC-955). The lines take the app
// line's connection type, so a cluster that requires TLS keeps requiring it.
func EnsureReaderLogin(cluster *unstructured.Unstructured, database string) (bool, error) {
	lines, found, err := unstructured.NestedStringSlice(cluster.Object, "spec", "postgresql", "pg_hba")
	if err != nil {
		return false, err
	}
	if !found || len(lines) == 0 {
		return false, ErrClusterHasNoHBA
	}
	if rewritten, found := readerLinesAsGroup(lines); found {
		if slices.Equal(rewritten, lines) {
			return false, nil
		}
		return true, unstructured.SetNestedStringSlice(cluster.Object, rewritten, "spec", "postgresql", "pg_hba")
	}
	appAt, connType := -1, ""
	for i, line := range lines {
		fields := strings.Fields(line)
		if len(fields) >= 5 && fields[2] == "app" && fields[len(fields)-1] == "scram-sha-256" && (fields[0] == hbaHost || fields[0] == hbaHostSSL) {
			appAt, connType = i, fields[0]
		}
	}
	if appAt < 0 {
		return false, ErrClusterHasNoHBA
	}
	block := pgroles.ReaderHBA(connType, database)
	if len(block) < 2 {
		return false, ErrReaderDatabaseName
	}
	rewritten := append(append(append([]string{}, lines[:appAt+1]...), block...), lines[appAt+1:]...)
	return true, unstructured.SetNestedStringSlice(cluster.Object, rewritten, "spec", "postgresql", "pg_hba")
}

// readerLinesAsGroup rewrites the lines that name the reader alone to name it and its members, and says whether the
// reader had lines at all. Previews' logins are members of the reader; a line for the reader alone lets them past
// the lines that keep it to the project's database.
func readerLinesAsGroup(lines []string) ([]string, bool) {
	rewritten, found := make([]string, len(lines)), false
	for i, line := range lines {
		rewritten[i] = line
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		switch fields[2] {
		case pgroles.ReaderRole:
			fields[2] = "+" + pgroles.ReaderRole
			rewritten[i] = strings.Join(fields, " ")
			found = true
		case "+" + pgroles.ReaderRole:
			found = true
		}
	}
	return rewritten, found
}
