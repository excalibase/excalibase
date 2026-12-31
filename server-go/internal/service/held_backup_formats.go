package service

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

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
	// heldMySQLDumpBody runs over the mark, the number of login arguments (logins), and the arguments: the login
	// arguments first, then the dump arguments (heldShellCommand). It refuses a server that is not writable (a replica is super_read_only) before dumping, and prints
	// the mark only after mysqldump and gzip both exit 0. bash, which the MOCO image both modes run carries, gives
	// pipefail, so a mysqldump that fails is never hidden by a gzip that succeeds.
	heldMySQLDumpBody = `[ "$(mysql "${@:1:logins}" -NBe 'SELECT @@super_read_only')" = 0 ] || exit 1; ` +
		`dump_mysql 2h "$logins" "${@: -1}" "$@" | gzip -1 && printf '%s' "$mark"`
)

// heldFormat is how a database of one engine is dumped into its held backup.
type heldFormat struct {
	recordType string
	extension  string
	tool       string
	command    func(inst *domain.DatabaseInstance, mark string) []string
	// restore loads the object of size bytes, on stdin, into the new database inst; nil for a format that cannot be loaded into a new database yet.
	restore func(inst *domain.DatabaseInstance, mark string, size int64) []string
}

var (
	heldPgDumpFormat = heldFormat{recordType: HeldBackupTypePgDump, extension: heldBackupExtension, tool: "pg_dump",
		command: func(inst *domain.DatabaseInstance, mark string) []string {
			return heldDumpCommand(inst.DatabaseName, mark)
		},
		restore: heldPgRestoreCommand}
	heldMySQLDumpFormat = heldFormat{recordType: HeldBackupTypeMySQLDump, extension: heldMySQLExtension, tool: "mysqldump",
		command: heldMySQLDumpCommand, restore: heldMySQLRestoreCommand}
)

// heldFormatOf is the format of the database's held backup. A DocumentDB database is copied whole (held_backup_documentdb.go).
func heldFormatOf(inst *domain.DatabaseInstance) (heldFormat, bool) {
	switch {
	case inst.DocumentDB:
		return heldBaseBackupFormat, true
	case inst.DatabaseName == "":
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
	args := append(slices.Clone(login), "--single-transaction", "--routines", "--triggers", "--events", "--hex-blob", "--no-tablespaces",
		"--set-gtid-purged=OFF", "--max-allowed-packet=1073741824", "--", inst.DatabaseName)
	return heldShellCommand("bash", "set -o pipefail; "+mysqlDumpShell, mark, []string{"logins=" + strconv.Itoa(len(login))}, args, heldMySQLDumpBody)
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
		primary, err := p.postgresPrimary(ctx, inst)
		return primary, defaultPostgresSuperuser, err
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

// postgresPrimary is the pod CloudNativePG reports as the cluster's primary right now, which after a failover is not
// the first pod. A cluster that names none is an error: no pod is guessed.
func (p *PodDumpStreamer) postgresPrimary(ctx context.Context, inst *domain.DatabaseInstance) (string, error) {
	if err := inst.Infra.Validate(); err != nil {
		return "", fmt.Errorf("find the Postgres primary of %s: %w", inst.ProjectID, err)
	}
	cluster, err := p.client.GetCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, inst.Infra.PostgresCluster())
	if err != nil {
		return "", fmt.Errorf("read the Postgres cluster of %s: %w", inst.ProjectID, err)
	}
	primary, _, _ := unstructured.NestedString(cluster.Object, cnpgStatusField, currentPrimaryField)
	if primary == "" {
		return "", fmt.Errorf("find the Postgres primary of %s: the cluster reports none", inst.ProjectID)
	}
	return primary, nil
}
