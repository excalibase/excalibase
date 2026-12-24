package service

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// The customer's own data on each engine: its database files, never the logs, which the volume's room is for.
const (
	// Temporary files are taken off. Written for a BusyBox du too, which has no --exclude.
	postgresDataSize = `{ du -sk "$PGDATA/base"; du -sk "$PGDATA/base/pgsql_tmp" 2>/dev/null; } | ` +
		`awk 'NR==1{b=$1} NR==2{t=$1} END{if (NR) print b-t}'`
	// mysqlDataSize prints the KiB the data files take, then the bytes deleted rows left free inside them,
	// which new rows take first: a MySQL file does not shrink on DELETE.
	mysqlFilesSize   = `du -sk --exclude='binlog.*' --exclude='#innodb_redo' --exclude='#innodb_temp' --exclude='undo_*' /var/lib/mysql/data | cut -f1`
	mysqlFreeInFiles = `mysql --defaults-extra-file=` + provisioner.MOCOAdminDefaultsFile + ` --batch --skip-column-names -e "SET SESSION information_schema_stats_expiry = 0; ` +
		`SELECT COALESCE(SUM(DATA_FREE), 0) FROM information_schema.TABLES WHERE TABLE_SCHEMA NOT IN ('mysql', 'sys', 'performance_schema', 'information_schema')"`
	mysqlDataSize = mysqlFilesSize + " && " + mysqlFreeInFiles
)

// planDisk is what a database with room is measured against, and where it stands.
type planDisk struct {
	size, line int64
	held       bool
}

// parseMySQLData is the customer's data in bytes from mysqlDataSize's two lines.
func parseMySQLData(output string) (int64, error) {
	lines := strings.Fields(output)
	if len(lines) != 2 {
		return 0, unreadableReading(output)
	}
	kib, kibErr := strconv.ParseInt(lines[0], 10, 64)
	free, freeErr := strconv.ParseInt(lines[1], 10, 64)
	if kibErr != nil || freeErr != nil {
		return 0, unreadableReading(output)
	}
	return max(0, kib*kibibyte-free), nil
}

func parseKiB(output string) (int64, error) {
	kib, err := strconv.ParseInt(strings.TrimSpace(output), 10, 64)
	return kib * kibibyte, err
}

// planDiskBytes is the plan disk of a database whose volume was made with room (EXC-1260). roomed is
// false for a database made before: its whole volume is measured. An error says it is not known which
// it is, so that no figure is given: the volume's would be the wrong one.
func (s *MetricsService) planDiskBytes(ctx context.Context, inst *domain.DatabaseInstance) (found planDisk, roomed bool, err error) {
	// A record with no stored names has no cluster of its own to read.
	if inst.Infra.Validate() != nil {
		return planDisk{}, false, nil
	}
	gvr, name, plan := k8s.CNPGClusterGVR, "", k8s.ClusterPlanDisk
	if inst.DBType == domain.MySQL {
		gvr, name, plan = k8s.MOCOClusterGVR, k8s.MySQLClusterName(inst.Infra), k8s.MySQLPlanDisk
	} else {
		name = inst.Infra.PostgresCluster()
	}
	cluster, err := s.k8sClient.GetCRD(ctx, gvr, inst.Namespace, name)
	if apierrors.IsNotFound(err) {
		return planDisk{}, false, nil
	}
	if err != nil {
		return planDisk{}, false, fmt.Errorf("read the cluster: %w", err)
	}
	if !k8s.HasDiskRoom(cluster) {
		return planDisk{}, false, nil
	}
	disk, err := plan(cluster)
	if err != nil {
		return planDisk{}, false, fmt.Errorf("plan disk: %w", err)
	}
	_, held := k8s.ReadDiskReadOnly(cluster)
	return planDisk{size: disk.Value(), line: k8s.ReadDiskLine(cluster).Files, held: held}, true, nil
}

// dataUsage is the customer's data on the primary against a plan disk of size bytes.
func (s *MetricsService) dataUsage(ctx context.Context, inst *domain.DatabaseInstance, volume databaseVolume, size int64) (k8s.AppDiskUsage, error) {
	command, parse := postgresDataSize, parseKiB
	if inst.DBType == domain.MySQL {
		command, parse = mysqlDataSize, parseMySQLData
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
		bytes, err := parse(output)
		if err != nil {
			failed = err
			continue
		}
		largest, read = max(largest, bytes), true
	}
	if !read {
		return k8s.AppDiskUsage{}, fmt.Errorf("no instance's data could be sized: %w", failed)
	}
	return k8s.AppDiskUsage{UsedBytes: largest, SizeBytes: size}, nil
}
