package provisioner

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// waitNoCopy is whether semi-sync goes on waiting when too few copies are
// connected. MOCO never reads or sets it, and MySQL sets it back to ON when it
// restarts. OFF lets a primary commit alone until a copy has caught up.
const waitNoCopy = "rpl_semi_sync_master_wait_no_slave"

const (
	semiSyncStatus      = "rpl_semi_sync_master_status"
	mysqlAdminPort      = "33062"
	mysqlTooManyClients = "Too many connections"
)

const copyLinkSQL = "SELECT variable_name, variable_value FROM performance_schema.global_variables " +
	"WHERE variable_name = '" + waitNoCopy + "' " +
	"UNION ALL SELECT variable_name, variable_value FROM performance_schema.global_status " +
	"WHERE variable_name IN ('Rpl_semi_sync_master_clients', 'Rpl_semi_sync_master_status')"

// CopyLink is what one server says about the copies that confirm its commits.
type CopyLink struct {
	// WaitsForAbsentCopies is rpl_semi_sync_master_wait_no_slave.
	WaitsForAbsentCopies bool
	// Connected counts the semi-sync copies connected now.
	Connected int
	// Waiting is semi-sync in force: a commit waits for a copy.
	Waiting bool
}

// CopyLink asks one instance about its semi-sync copies.
func (p *MySQLProvisioner) CopyLink(ctx context.Context, namespace, pod string) (CopyLink, error) {
	out, err := p.adminStatement(ctx, namespace, pod, copyLinkSQL)
	if err != nil {
		return CopyLink{}, fmt.Errorf("ask %s about its copies: %w", pod, err)
	}
	values := mysqlVariables(out)
	connected, err := strconv.Atoi(values[semiSyncClients])
	wait, known := values[waitNoCopy]
	if err != nil || !known {
		return CopyLink{}, fmt.Errorf("%s did not say how its copies are connected", pod)
	}
	return CopyLink{
		WaitsForAbsentCopies: strings.EqualFold(wait, "ON"),
		Connected:            connected,
		Waiting:              strings.EqualFold(values[semiSyncStatus], "ON"),
	}, nil
}

// SetWaitForCopies sets the variable on one instance and reads it back.
func (p *MySQLProvisioner) SetWaitForCopies(ctx context.Context, namespace, pod string, wait bool) error {
	value, want := "OFF", "0"
	if wait {
		value, want = "ON", "1"
	}
	statement := "SET GLOBAL " + waitNoCopy + " = " + value + "; SELECT @@GLOBAL." + waitNoCopy
	out, err := p.adminStatement(ctx, namespace, pod, statement)
	if err != nil {
		return fmt.Errorf("set %s %s on %s: %w", waitNoCopy, value, pod, err)
	}
	if strings.TrimSpace(out) != want {
		return fmt.Errorf("%s on %s did not read back as %s", waitNoCopy, pod, value)
	}
	return nil
}

// adminStatement runs a statement without secrets on one instance as MOCO's
// admin, over the socket, or on the admin port when every ordinary connection
// is taken. mysqld listens for that port on the pod's own name only.
func (p *MySQLProvisioner) adminStatement(ctx context.Context, namespace, pod, statement string) (string, error) {
	out, err := p.adminLogin(ctx, namespace, pod, statement)
	if err != nil && strings.Contains(err.Error(), mysqlTooManyClients) {
		return p.adminLogin(ctx, namespace, pod, statement, "--protocol=tcp", "-h", pod, "-P"+mysqlAdminPort)
	}
	return out, err
}

func (p *MySQLProvisioner) adminLogin(ctx context.Context, namespace, pod, statement string, login ...string) (string, error) {
	limit := int(p.probeTimeout.Seconds()) + statementClientGraceSeconds
	askCtx, cancel := context.WithTimeout(ctx, p.probeTimeout)
	defer cancel()
	cmd := []string{timeoutCommand, strconv.Itoa(limit), mysqlClient, "--defaults-extra-file=" + mysqlAdminCnf}
	cmd = append(cmd, login...)
	cmd = append(cmd, mysqlBatchFlag, mysqlSkipNamesFlag, "-e", statement)
	return p.client.ExecInPod(askCtx, namespace, pod, mysqlContainer, cmd)
}

// mysqlVariables reads "name<TAB>value" lines, by lower-case name.
func mysqlVariables(out string) map[string]string {
	values := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		name, value, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if ok {
			values[strings.ToLower(name)] = strings.TrimSpace(value)
		}
	}
	return values
}
