package service

import (
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A held backup of a DocumentDB database is one physical copy of its whole Postgres server (pg_basebackup, one
// gzipped tar with the WAL it needs) at <kind>/<container>/<db>/<id>.tar.gz. pg_dump leaves out the extension's
// collection catalog, so a logical dump would not bring the documents back; the copy does, and it restores whole or
// not at all: unpack it as a new data directory and start the same image on it. The copy is one consistent snapshot
// taken while the server runs. A server it cannot copy (an extra tablespace, a refused login, a WAL segment gone)
// is recorded FAILED, never a partial export.
const (
	HeldBackupTypeBaseBackup = "pg_basebackup"
	heldBaseBackupExtension  = ".tar.gz"
	// heldBaseBackupScript prints the mark ($1) only after pg_basebackup exits 0. Its values arrive as arguments.
	heldBaseBackupScript = `mark=$1; shift; pg_basebackup "$@" && printf '%s' "$mark"`
	// CloudNativePG's own replication login inside the pod: its client certificate and the CA of its server.
	// pg_hba admits streaming_replica to replication by certificate from anywhere, so the copy needs no password.
	heldPodCertificates = "/controller/certificates/"
	heldReplicationRole = "streaming_replica"
	// The single host's database socket, which pg_hba trusts for replication.
	heldDockerSocketDirectory = "/var/run/postgresql"
)

var heldBaseBackupFormat = heldFormat{recordType: HeldBackupTypeBaseBackup, extension: heldBaseBackupExtension, tool: "pg_basebackup",
	command: heldBaseBackupCommand}

// heldBaseBackupCommand writes the tar to stdout with its WAL (-Xfetch, the only way to put the WAL in a tar on
// stdout), gzipped, after a fast checkpoint so a removal does not wait on one.
func heldBaseBackupCommand(inst *domain.DatabaseInstance, mark string) []string {
	return []string{"sh", "-c", heldBaseBackupScript, "sh", mark,
		"-Ft", "-z", "-Z1", "-Xfetch", "-cfast", "-D-", "-w", "-d", heldBaseBackupConninfo(modeOf(inst))}
}

func heldBaseBackupConninfo(mode domain.DeploymentMode) string {
	if mode == domain.ModeDocker {
		return "host=" + heldDockerSocketDirectory + " user=" + defaultPostgresSuperuser
	}
	return "host=localhost user=" + heldReplicationRole + " sslmode=verify-ca" +
		" sslcert=" + heldPodCertificates + "streaming_replica.crt" +
		" sslkey=" + heldPodCertificates + "streaming_replica.key" +
		" sslrootcert=" + heldPodCertificates + "server-ca.crt"
}
