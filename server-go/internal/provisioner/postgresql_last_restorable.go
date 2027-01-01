package provisioner

import (
	"context"
	"log"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// lastRestorableLimit bounds the question to a database about to stop.
const lastRestorableLimit = 30 * time.Second

// lastRestorableCommand reads the database's clock, then commits and closes the log segment, each by itself:
// a recovery knows that it reached a time only by a later commit. The commit waits for no standby, which may be down.
var lastRestorableCommand = []string{"psql", "-X", "-tAq", "-U", defaultPostgresSuperuser, "-d", maintenanceConninfo, "-v", psqlStopOnError,
	"-c", "SET synchronous_commit = local",
	"-c", `SELECT to_char(clock_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')`,
	"-c", "SELECT txid_current()",
	"-c", "SELECT pg_switch_wal()"}

// lastRestorable is the moment a database about to be paused can still be restored to, or "" where it cannot be
// told: a pause never fails on it, and a restore to a later time is then judged by the recovery itself (EXC-1561).
// A serverless database is stopped and started by the warm pool, which keeps no note.
func (p *PostgreSQLProvisioner) lastRestorable(ctx context.Context, namespace, clusterName string) string {
	cluster, err := p.client.GetCRD(ctx, k8s.CNPGClusterGVR, namespace, clusterName)
	if err != nil || k8s.ClusterAsleep(cluster) || cluster.GetLabels()[k8s.ServerlessLabel] == "true" {
		return ""
	}
	primary, _, _ := unstructured.NestedString(cluster.Object, clusterStatus, "currentPrimary")
	if primary == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, lastRestorableLimit)
	defer cancel()
	out, err := p.client.ExecInPod(ctx, namespace, primary, postgresContainerRole, lastRestorableCommand)
	if err != nil {
		log.Printf("WARN: pause of %s: the last moment that can be restored is not known: %v", clusterName, err)
		return ""
	}
	moment, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	if _, err := time.Parse(time.RFC3339Nano, moment); err != nil {
		log.Printf("WARN: pause of %s: unexpected answer about the last moment that can be restored: %q", clusterName, out)
		return ""
	}
	return moment
}
