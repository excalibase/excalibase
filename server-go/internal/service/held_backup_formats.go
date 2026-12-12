package service

import (
	"context"
	"fmt"
	"strconv"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// A held backup of a MySQL database is one gzipped mysqldump of it at <kind>/<container>/<db>/<id>.sql.gz, read back
// with `gunzip | mysql <any database>`. It carries the routines, triggers and events: they are the customer's database
// as much as its tables, and a restore without them silently loses code. Accounts are server-wide and left out, as
// pg_dump leaves out roles.
const (
	heldMySQLExtension = ".sql.gz"
	// heldMySQLDumpScript takes the mark ($1), the number of login arguments ($2), those login arguments and then the
	// dump arguments. It refuses a server that is not writable (a replica is super_read_only) before dumping, and prints
	// the mark only after mysqldump and gzip both exit 0. bash, which the MOCO image both modes run carries, gives
	// pipefail, so a mysqldump that fails is never hidden by a gzip that succeeds.
	heldMySQLDumpScript = `set -o pipefail; mark=$1; logins=$2; shift 2; ` +
		`[ "$(mysql "${@:1:logins}" -NBe 'SELECT @@super_read_only')" = 0 ] || exit 1; ` +
		`mysqldump "$@" | gzip -1 && printf '%s' "$mark"`
)

// heldFormat is how a database of one engine is dumped into its held backup.
type heldFormat struct {
	recordType string
	extension  string
	tool       string
	command    func(inst *domain.DatabaseInstance, mark string) []string
}

var (
	heldPgDumpFormat = heldFormat{recordType: HeldBackupTypePgDump, extension: heldBackupExtension, tool: "pg_dump",
		command: func(inst *domain.DatabaseInstance, mark string) []string {
			return heldDumpCommand(inst.DatabaseName, mark)
		}}
	heldMySQLDumpFormat = heldFormat{recordType: HeldBackupTypeMySQLDump, extension: heldMySQLExtension, tool: "mysqldump",
		command: heldMySQLDumpCommand}
)

// heldFormatOf is the format of the database's held backup. A DocumentDB database has none: pg_dump leaves out the
// extension's collection catalog, so its documents would not come back, and its own backups are what is kept.
func heldFormatOf(inst *domain.DatabaseInstance) (heldFormat, bool) {
	switch {
	case inst.DatabaseName == "" || inst.DocumentDB:
		return heldFormat{}, false
	case engineOf(inst) == domain.MySQL:
		return heldMySQLDumpFormat, true
	case engineOf(inst) == domain.PostgreSQL:
		return heldPgDumpFormat, true
	}
	return heldFormat{}, false
}

// heldMySQLDumpCommand dumps one database in one consistent read. The name comes after "--", so no name reads as an
// option, and without --databases the dump names no database and restores into any.
func heldMySQLDumpCommand(inst *domain.DatabaseInstance, mark string) []string {
	login := heldMySQLLogin(modeOf(inst))
	cmd := append([]string{"bash", "-c", heldMySQLDumpScript, "bash", mark, strconv.Itoa(len(login))}, login...)
	return append(cmd, "--single-transaction", "--routines", "--triggers", "--events", "--hex-blob", "--no-tablespaces",
		"--set-gtid-purged=OFF", "--max-allowed-packet=1073741824", "--", inst.DatabaseName)
}

// heldMySQLLogin logs in without a password ever passing through the platform: MOCO's admin login file inside its
// mysqld container, and on a single host root over the container's own socket.
func heldMySQLLogin(mode domain.DeploymentMode) []string {
	if mode == domain.ModeDocker {
		return []string{"--socket=" + provisioner.MySQLSocket, "-uroot"}
	}
	return []string{"--defaults-extra-file=" + provisioner.MOCOAdminDefaultsFile}
}

// dumpHome is the pod and container a database's dump runs in: the MOCO primary's mysqld, or the Postgres primary.
func (p *PodDumpStreamer) dumpHome(ctx context.Context, inst *domain.DatabaseInstance) (pod, container string, err error) {
	if engineOf(inst) != domain.MySQL {
		return inst.Infra.PostgresPrimaryPod(), defaultPostgresSuperuser, nil
	}
	cluster, err := p.client.GetCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
	if err != nil {
		return "", "", fmt.Errorf("read the MySQL cluster of %s: %w", inst.ProjectID, err)
	}
	primary, err := k8s.MySQLPrimaryPodStrict(cluster)
	if err != nil {
		return "", "", fmt.Errorf("find the MySQL primary of %s: %w", inst.ProjectID, err)
	}
	return primary, provisioner.MOCOMySQLContainer, nil
}
