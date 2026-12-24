package service

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// The customer's own data on each engine: its database files, never the logs, which the volume's room is for.
const (
	// Temporary files are taken off. Written for a BusyBox du too, which has no --exclude.
	postgresDataSize = `{ du -sk "$PGDATA/base"; du -sk "$PGDATA/base/pgsql_tmp" 2>/dev/null; } | ` +
		`awk 'NR==1{b=$1} NR==2{t=$1} END{if (NR) print b-t}'`
	mysqlDataSize    = `du -sk --exclude='binlog.*' --exclude='#innodb_redo' --exclude='#innodb_temp' --exclude='undo_*' /var/lib/mysql/data | cut -f1`
)

// planDiskBytes is the plan disk of a database whose volume was made with room (EXC-1260). ok is false
// for a database made before, or one whose cluster cannot be read: its whole volume is measured.
func (s *MetricsService) planDiskBytes(ctx context.Context, inst *domain.DatabaseInstance) (int64, bool) {
	gvr, name, plan := k8s.CNPGClusterGVR, "", k8s.ClusterPlanDisk
	if inst.DBType == domain.MySQL {
		gvr, name, plan = k8s.MOCOClusterGVR, k8s.MySQLClusterName(inst.Infra), k8s.MySQLPlanDisk
	} else {
		name = inst.Infra.PostgresCluster()
	}
	cluster, err := s.k8sClient.GetCRD(ctx, gvr, inst.Namespace, name)
	if err != nil || !k8s.HasDiskRoom(cluster) {
		return 0, false
	}
	size, err := plan(cluster)
	if err != nil {
		log.Printf("metrics of %s: plan disk: %v", inst.ProjectID, err)
		return 0, false
	}
	return size.Value(), true
}

// dataUsage is the customer's data on the primary against a plan disk of size bytes.
func (s *MetricsService) dataUsage(ctx context.Context, inst *domain.DatabaseInstance, volume databaseVolume, size int64) (k8s.AppDiskUsage, error) {
	command := postgresDataSize
	if inst.DBType == domain.MySQL {
		command = mysqlDataSize
	}
	var largest int64
	read := false
	var failed error
	for _, pod := range s.volumePods(ctx, inst, volume) {
		output, err := s.k8sClient.ExecInPod(ctx, inst.Namespace, pod, volume.container, []string{"sh", "-c", command})
		if err != nil {
			failed = err
			continue
		}
		kib, err := strconv.ParseInt(strings.TrimSpace(output), 10, 64)
		if err != nil {
			failed = err
			continue
		}
		largest, read = max(largest, kib*kibibyte), true
	}
	if !read {
		return k8s.AppDiskUsage{}, fmt.Errorf("no instance's data could be sized: %w", failed)
	}
	return k8s.AppDiskUsage{UsedBytes: largest, SizeBytes: size}, nil
}
