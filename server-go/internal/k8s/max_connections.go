package k8s

import (
	"strconv"

	"github.com/excalibase/provisioning-poc/internal/config"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const maxConnectionsParameter = "max_connections"

// ClusterConnectionLimit is the max_connections the cluster asks for; a
// cluster that names none runs Postgres's own 100.
func ClusterConnectionLimit(cluster *unstructured.Unstructured) int {
	spec, _, _ := unstructured.NestedMap(cluster.Object, "spec")
	params := postgresParameters(spec)
	if value, ok := params[maxConnectionsParameter].(string); ok {
		if limit, err := strconv.Atoi(value); err == nil && limit > 0 {
			return limit
		}
	}
	return config.DefaultMaxConnections
}

// raiseConnections gives params the plan's max_connections when that is more
// than the cluster has, and otherwise leaves it as it is. Changing it needs a
// restart, which only a plan change that rolls the pods anyway may spend; a
// lower number would cut off a customer who uses more, so it is never lowered.
func raiseConnections(params map[string]interface{}, current int, tier config.TierConfig) {
	if want := tier.ConnectionLimit(); want > current {
		params[maxConnectionsParameter] = strconv.Itoa(want)
	}
}
