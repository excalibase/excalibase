package k8s

import (
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// ClusterAppPassword is the owner password the mock's operator gives a Cluster.
func ClusterAppPassword(cluster string) string { return "operator-generated-" + cluster }

// bootstrapDatabasePath is where a Cluster's bootstrap names its database.
var bootstrapDatabasePath = strings.Split("spec.bootstrap.initdb.database", ".")

// nameSecretDatabase has a cluster's owner secret name the database its bootstrap names, as CNPG's does. The
// caller holds the lock.
func (m *MockClient) nameSecretDatabase(secretKey, clusterKey string) {
	cluster, ok := m.CRDs[clusterKey]
	if !ok {
		return
	}
	if database, found, err := unstructured.NestedString(cluster.Object, bootstrapDatabasePath...); err == nil && found {
		m.Secrets[secretKey]["dbname"] = []byte(database)
	}
}
