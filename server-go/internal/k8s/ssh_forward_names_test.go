package k8s

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// The address an SSH tunnel is connected to (EXC-966) must be the very
// Service the platform's own clients use for that engine.
func TestSSHForwardForIsTheServiceThePlatformDials(t *testing.T) {
	const namespace = "ns-one"
	names := domain.NewInfraNames("proj-a3k9fx7b2k")
	cases := map[string]struct {
		dbType     domain.DatabaseType
		documentDB bool
		port       int
		wantHost   string
	}{
		"mysql primary":      {domain.MySQL, false, domain.SSHPortMySQL, MySQLPrimaryHost(names, namespace)},
		"documentdb gateway": {domain.PostgreSQL, true, config.DocumentDBGatewayPort, DocumentDBServiceHost(names, namespace)},
		"postgres read-write": {domain.PostgreSQL, false, domain.SSHPortPostgres,
			names.PostgresService("rw") + "." + namespace + ".svc.cluster.local"},
		"postgres read-write, spelled out": {domain.PostgreSQL, false, 5432, "proj-a3k9fx7b2k-postgres-rw.ns-one.svc.cluster.local"},
	}
	for name, tc := range cases {
		inst := &domain.DatabaseInstance{ProjectID: "proj-a3k9fx7b2k", DBType: tc.dbType, DocumentDB: tc.documentDB, Namespace: namespace, Infra: names}
		forward, ok := domain.SSHForwardFor(inst, tc.port)
		if !ok || forward.Host != tc.wantHost || forward.Port != tc.port {
			t.Errorf("%s: tunnel dials %s:%d, the platform dials %s:%d", name, forward.Host, forward.Port, tc.wantHost, tc.port)
		}
	}
}
