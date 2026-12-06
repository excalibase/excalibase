package domain

import (
	"errors"
	"strconv"
)

// ErrInfraNamesMissing is returned when a stored infra name is empty. There is
// no fallback to the project id: an unresolved name must fail.
var ErrInfraNamesMissing = errors.New("database infra names are not stored")

// InfraNames are the names of a database's infrastructure objects. They are
// stored per database and read back as stored, because a CNPG cluster cannot be
// renamed: a database whose public id changes keeps the names it was built with.
type InfraNames struct {
	ClusterName  string // cluster, pods, services, network policies
	VaultKey     string // vault path key
	CDCKey       string // CDC / NATS subject key
	BackupPrefix string // object-store names and backup prefix
	SecretPrefix string // cluster and credential Secrets
	HostLabel    string // public host label
}

// NewInfraNames derives every name from one key. Legacy rows are backfilled
// with their project id; new databases use their canonical key.
func NewInfraNames(key string) InfraNames {
	required(key)
	return InfraNames{
		ClusterName: key, VaultKey: key, CDCKey: key,
		BackupPrefix: key, SecretPrefix: key, HostLabel: key,
	}
}

// Validate fails when any name is empty.
func (n InfraNames) Validate() error {
	for _, name := range []string{n.ClusterName, n.VaultKey, n.CDCKey, n.BackupPrefix, n.SecretPrefix, n.HostLabel} {
		if name == "" {
			return ErrInfraNamesMissing
		}
	}
	return nil
}

// Each name below is a stored base plus the fixed suffix of one object kind.

// PostgresCluster is the CNPG cluster name.
func (n InfraNames) PostgresCluster() string { return required(n.ClusterName) + "-postgres" }

// PostgresPrimaryPod is the first pod of the cluster, the primary at creation.
func (n InfraNames) PostgresPrimaryPod() string { return n.PostgresPod(1) }

// PostgresPod is the pod with the given CNPG ordinal.
func (n InfraNames) PostgresPod(ordinal int) string {
	return n.PostgresCluster() + "-" + strconv.Itoa(ordinal)
}

// PostgresService is one of the cluster's own services: "rw", "ro" or "r".
func (n InfraNames) PostgresService(role string) string {
	return n.PostgresCluster() + "-" + role
}

// PostgresOwnerSecret holds the owner credential CNPG generates.
func (n InfraNames) PostgresOwnerSecret() string { return required(n.SecretPrefix) + "-postgres-app" }

// PostgresCASecret holds the cluster's CA; CNPG names it after the cluster.
func (n InfraNames) PostgresCASecret() string { return n.PostgresCluster() + "-ca" }

// PostgresPublicService is the public LoadBalancer Service beside the cluster's own.
func (n InfraNames) PostgresPublicService() string { return required(n.HostLabel) + "-postgres-public" }

// MySQLPublicService is the public LoadBalancer Service of a MySQL database.
func (n InfraNames) MySQLPublicService() string { return required(n.HostLabel) + "-mysql-public" }

// BackfillInfra gives an instance that carries no stored names today's
// derivation: its project id. It mirrors the migration backfill and insert
// trigger for stores that have no database (file system, test doubles).
func BackfillInfra(inst *DatabaseInstance) {
	if inst != nil && inst.Infra == (InfraNames{}) {
		inst.Infra = NewInfraNames(inst.ProjectID)
	}
}

// ScheduledBackup is the CNPG ScheduledBackup of the cluster.
func (n InfraNames) ScheduledBackup() string { return n.PostgresCluster() + "-backup" }

// BackupObjectStore is the Barman object store the cluster archives to.
func (n InfraNames) BackupObjectStore() string { return required(n.BackupPrefix) + "-backups" }

// RecoverySourceObjectStore is the store a restore reads its source from.
func (n InfraNames) RecoverySourceObjectStore() string {
	return required(n.BackupPrefix) + "-recovery-source"
}

// DocumentDBCredentialSecret is the gateway's credential Secret.
func (n InfraNames) DocumentDBCredentialSecret() string {
	return required(n.SecretPrefix) + "-documentdb-credentials"
}

// DocumentDBService is the in-cluster Service of the DocumentDB gateway.
func (n InfraNames) DocumentDBService() string { return required(n.ClusterName) + "-documentdb" }

// PublicDBIngressPolicy is the policy that lets outside traffic reach the database.
func (n InfraNames) PublicDBIngressPolicy() string {
	return required(n.ClusterName) + "-db-public-ingress"
}

// MySQLCluster is the MOCO cluster name.
func (n InfraNames) MySQLCluster() string { return required(n.ClusterName) + "-mysql" }

// MySQLPrimaryService is the read-write Service MOCO points at the primary.
func (n InfraNames) MySQLPrimaryService() string { return "moco-" + n.MySQLCluster() + "-primary" }

// MySQLReadPublicService is the public Service of a MySQL database's replicas.
func (n InfraNames) MySQLReadPublicService() string {
	return required(n.HostLabel) + "-mysql-read-public"
}

// PostgresReadPublicService is the public Service of a Postgres database's replicas.
func (n InfraNames) PostgresReadPublicService() string {
	return required(n.HostLabel) + "-postgres-read-public"
}

// DocumentDBPublicService is the public Service of the DocumentDB gateway.
func (n InfraNames) DocumentDBPublicService() string {
	return required(n.HostLabel) + "-documentdb-public"
}

// NetworkPolicy is the namespace isolation policy of the database.
func (n InfraNames) NetworkPolicy() string { return required(n.ClusterName) + "-network-policy" }

// RestoreTemplateSecret holds the template an in-place restore recreates the cluster from.
func (n InfraNames) RestoreTemplateSecret() string {
	return required(n.SecretPrefix) + "-restore-template"
}

// WatcherTLSSecret holds the CDC watcher's client certificate.
func (n InfraNames) WatcherTLSSecret() string { return required(n.CDCKey) + "-cdc-watcher-tls" }

// DockerContainer is the single-host container of one kind: "postgres", "mysql", "documentdb", "watcher" or "walg".
func (n InfraNames) DockerContainer(kind string) string {
	return "excalibase-" + required(n.ClusterName) + "-" + kind
}

// required returns a stored name, and panics when it is empty: a name built
// from nothing would be "-postgres", the cluster of no database. A missing
// name is a bug at the caller (an instance built without its Infra), never a
// value to guess around.
func required(name string) string {
	if name == "" {
		panic(ErrInfraNamesMissing)
	}
	return name
}
