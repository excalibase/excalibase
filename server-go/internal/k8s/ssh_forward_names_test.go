package k8s

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// The address an SSH tunnel is connected to (EXC-966) must be the very
// Service the platform's own MySQL clients use.
func TestSSHForwardForMySQLIsThePrimaryHostThePlatformDials(t *testing.T) {
	names := domain.NewInfraNames("proj-a3k9fx7b2k")
	inst := &domain.DatabaseInstance{ProjectID: "proj-a3k9fx7b2k", DBType: domain.MySQL, Namespace: "ns-one", Infra: names}
	forward, ok := domain.SSHForwardFor(inst, domain.SSHPortMySQL)
	if !ok || forward.Host != MySQLPrimaryHost(names, "ns-one") {
		t.Fatalf("tunnel dials %q, the platform dials %q", forward.Host, MySQLPrimaryHost(names, "ns-one"))
	}
}
