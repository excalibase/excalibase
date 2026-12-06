package k8s

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// ReadReplicaOpts describes the CNPG cluster of a read replica (EXC-956): one
// copy that streams from another project's cluster and refuses writes until
// it is promoted.
type ReadReplicaOpts struct {
	// Cluster is the replica project's own cluster settings. Its copies are
	// forced to one and its backups are left off while it is a replica.
	Cluster         PostgreSQLClusterOpts
	SourceProjectID string
	SourceNamespace string
	// SourceInfra is the source database's stored names: the cluster to stream from is
	// named by them, never built from the project id.
	SourceInfra domain.InfraNames
	// StreamingUser logs in on the source with REPLICATION and a password;
	// PasswordSecret holds it under "password", CASecret holds the source's
	// server CA under "ca.crt". Both live in the replica's namespace. CASecret
	// must be made with ca.crt only: the source's own <cluster>-ca secret holds
	// the CA's private key (ca.key) as well and is never copied.
	//
	// Still to come with the slice that wires this up: a replication slot or
	// an archive source (a replica that lags past the source's WAL is lost), a
	// "hostssl replication" line in the source's pg_hba, and a NetworkPolicy
	// that admits the replica's namespace.
	StreamingUser  string
	PasswordSecret string
	CASecret       string
	// Promoted renders the cluster as a standalone primary (EXC-956): the replica switch off, which is all
	// CloudNativePG needs to promote it, and the password logins a replica closes opened again. The bootstrap and
	// the external cluster stay as they were; nothing streams from the source once the source's login is gone.
	Promoted bool
}

const hostnameTopologyKey = "kubernetes.io/hostname"

// BuildReadReplicaCluster builds the replica cluster: spec.replica on, a
// pg_basebackup bootstrap from the source, and an external cluster that names
// the source's read-write Service over verified TLS with a password role (not
// the rotating streaming_replica client certificate).
//
// The password-role form for pg_basebackup through connectionParameters has
// not been proven on a live cluster yet (plan EXC-904 section 7).
func BuildReadReplicaCluster(opts ReadReplicaOpts) (*unstructured.Unstructured, error) {
	if err := validateReadReplicaOpts(opts); err != nil {
		return nil, err
	}
	if err := validateTierSizing(opts.Cluster.Tier); err != nil {
		return nil, err
	}
	cluster := opts.Cluster
	cluster.Tier.Instances = 1
	cluster.Backup = nil
	object := BuildPostgreSQLCluster(cluster)
	spec := object.Object["spec"].(map[string]interface{})

	source := opts.SourceInfra.PostgresCluster()
	spec["bootstrap"] = map[string]interface{}{"pg_basebackup": map[string]interface{}{replicaSourceKey: source}}
	spec["replica"] = map[string]interface{}{replicaEnabledKey: !opts.Promoted, replicaSourceKey: source}
	spec["externalClusters"] = []interface{}{replicaExternalCluster(opts, source)}
	spec["affinity"] = awayFromSource(source, opts.SourceNamespace)
	if opts.Promoted {
		return object, nil
	}
	if err := readerOnlyLogins(object, clusterOwner(cluster)); err != nil {
		return nil, err
	}
	return object, nil
}

func validateReadReplicaOpts(opts ReadReplicaOpts) error {
	required := []struct{ name, value string }{
		{"source project", opts.SourceProjectID},
		{"source namespace", opts.SourceNamespace},
		{"streaming user", opts.StreamingUser},
		{"password secret", opts.PasswordSecret},
		{"CA secret", opts.CASecret},
	}
	for _, field := range required {
		if field.value == "" {
			return errors.New("a read replica needs its " + field.name)
		}
	}
	if err := opts.SourceInfra.Validate(); err != nil {
		return fmt.Errorf("a read replica needs its source's stored names: %w", err)
	}
	if opts.Cluster.ProjectID == opts.SourceProjectID {
		return errors.New("a read replica cannot stream from itself")
	}
	return nil
}

func replicaExternalCluster(opts ReadReplicaOpts, source string) map[string]interface{} {
	return map[string]interface{}{
		"name": source,
		"connectionParameters": map[string]interface{}{
			"host":    fmt.Sprintf("%s-rw.%s.svc", source, opts.SourceNamespace),
			"user":    opts.StreamingUser,
			"dbname":  replicaDatabase,
			"sslmode": "verify-full",
		},
		"sslRootCert":      map[string]interface{}{"name": opts.CASecret, "key": "ca.crt"},
		replicaPasswordKey: map[string]interface{}{"name": opts.PasswordSecret, "key": replicaPasswordKey},
	}
}

// awayFromSource prefers a node the source's pods are not on. Preferred, not
// required: a replica beside its primary is still a valid read replica, only
// not a safeguard against losing the machine.
func awayFromSource(source, sourceNamespace string) map[string]interface{} {
	return map[string]interface{}{
		"enablePodAntiAffinity": true,
		"podAntiAffinityType":   "preferred",
		replicaTopologyKey:      hostnameTopologyKey,
		"additionalPodAntiAffinity": map[string]interface{}{
			"preferredDuringSchedulingIgnoredDuringExecution": []interface{}{
				map[string]interface{}{
					"weight": int64(100),
					"podAffinityTerm": map[string]interface{}{
						replicaTopologyKey: hostnameTopologyKey,
						"namespaces":       []interface{}{sourceNamespace},
						"labelSelector": map[string]interface{}{
							"matchLabels": map[string]interface{}{cnpgClusterLabel: source},
						},
					},
				},
			},
		},
	}
}

const (
	replicaSourceKey   = "source"
	replicaEnabledKey  = "enabled"
	replicaDatabase    = "postgres"
	replicaPasswordKey = "password"
	replicaTopologyKey = "topologyKey"
)

// readerOnlyLogins leaves the read-only login as the one password login on a replica. A replica carries
// the source's roles, the owner's among them, but nobody holds the owner's password for this project: the
// line is closed and the owner refused by name.
func readerOnlyLogins(cluster *unstructured.Unstructured, owner string) error {
	lines, found, err := clusterPgHBA(cluster)
	if err != nil || !found {
		return errors.Join(ErrClusterHasNoHBA, err)
	}
	kept := make([]string, 0, len(lines)+2)
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) >= 5 && fields[len(fields)-1] == "scram-sha-256" && (fields[2] == "app" || fields[2] == owner) {
			continue
		}
		kept = append(kept, line)
	}
	for _, role := range []string{"app", owner} {
		if reject := hbaHost + " all " + role + " all reject"; !slices.Contains(kept, reject) {
			kept = append(kept, reject)
		}
	}
	return setClusterHBA(cluster, kept)
}
