package k8s

import (
	"errors"
	"fmt"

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
	// StreamingUser logs in on the source with REPLICATION and a password;
	// PasswordSecret holds it under "password", CASecret holds the source's
	// server CA under "ca.crt". Both live in the replica's namespace.
	StreamingUser  string
	PasswordSecret string
	CASecret       string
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

	source := opts.SourceProjectID + postgresSuffix
	spec["bootstrap"] = map[string]interface{}{"pg_basebackup": map[string]interface{}{replicaSourceKey: source}}
	spec["replica"] = map[string]interface{}{replicaEnabledKey: true, replicaSourceKey: source}
	spec["externalClusters"] = []interface{}{replicaExternalCluster(opts, source)}
	spec["affinity"] = awayFromSource(source, opts.SourceNamespace)
	return object, nil
}

func validateReadReplicaOpts(opts ReadReplicaOpts) error {
	for name, value := range map[string]string{
		"source project":   opts.SourceProjectID,
		"source namespace": opts.SourceNamespace,
		"streaming user":   opts.StreamingUser,
		"password secret":  opts.PasswordSecret,
		"CA secret":        opts.CASecret,
	} {
		if value == "" {
			return errors.New("a read replica needs its " + name)
		}
	}
	return nil
}

func replicaExternalCluster(opts ReadReplicaOpts, source string) map[string]interface{} {
	return map[string]interface{}{
		"name": source,
		"connectionParameters": map[string]interface{}{
			"host":    fmt.Sprintf("%s-rw.%s.svc.cluster.local", source, opts.SourceNamespace),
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
