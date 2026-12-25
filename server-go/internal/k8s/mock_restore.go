package k8s

import (
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// WriteStopAnswer is what a healthy Postgres says to the statements a restore
// closes and opens a database with.
func WriteStopAnswer(stdin string) (string, bool) {
	switch {
	case strings.Contains(stdin, "FROM pg_hba_file_rules WHERE type = 'host' AND database = '{all}'"):
		return "t\n", true
	case strings.HasPrefix(stdin, "SELECT count(pg_terminate_backend(pid"):
		return "0\n", true
	}
	return "", false
}

func withWriteStopAnswer(err error, stdin, out string) string {
	if answer, ok := WriteStopAnswer(stdin); ok && err == nil {
		return answer
	}
	return out
}

const mysqlClusterKindName = "MySQLCluster"

// confirmClusteringStop is MOCO confirming that it stopped acting on a cluster.
func confirmClusteringStop(obj *unstructured.Unstructured) *unstructured.Unstructured {
	if obj.GetKind() == mysqlClusterKindName && RestoreStoppedWrites(obj) {
		_ = unstructured.SetNestedSlice(obj.Object, []interface{}{map[string]interface{}{
			"type": mocoClusteringActive, statusField: mocoConditionFalse,
		}}, statusField, mocoConditionsField)
	}
	return obj
}
