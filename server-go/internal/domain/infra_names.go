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
func (n InfraNames) PostgresCluster() string { return n.ClusterName + "-postgres" }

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
func (n InfraNames) PostgresOwnerSecret() string { return n.SecretPrefix + "-postgres-app" }

// PostgresCASecret holds the cluster's CA; CNPG names it after the cluster.
func (n InfraNames) PostgresCASecret() string { return n.PostgresCluster() + "-ca" }

// PostgresPublicService is the public LoadBalancer Service beside the cluster's own.
func (n InfraNames) PostgresPublicService() string { return n.HostLabel + "-postgres-public" }

// MySQLPublicService is the public LoadBalancer Service of a MySQL database.
func (n InfraNames) MySQLPublicService() string { return n.HostLabel + "-mysql-public" }

// BackfillInfra gives an instance that carries no stored names today's
// derivation: its project id. It mirrors the migration backfill and insert
// trigger for stores that have no database (file system, test doubles).
func BackfillInfra(inst *DatabaseInstance) {
	if inst != nil && inst.Infra == (InfraNames{}) {
		inst.Infra = NewInfraNames(inst.ProjectID)
	}
}
