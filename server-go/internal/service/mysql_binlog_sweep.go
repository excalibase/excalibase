package service

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const (
	// mysqlFirstBackupRetry is how long a first backup that was asked for is waited on.
	mysqlFirstBackupRetry = 30 * time.Minute
	// Staff are told when logs could not be removed, or stayed above mysqlBinlogPile, for this long:
	// a new database's room is 3GiB, so this is well before the disk fills.
	mysqlStuckGrace  = 3 * time.Minute
	mysqlBinlogPile  = int64(1) << 30
	mysqlPileMetric  = "database.disk.binlogs"
	mysqlPileMessage = "Project %s: its MySQL binary logs are not being removed (a copy or the upload is behind); " +
		"the disk will fill and the database turn read-only"
)

// DiskHolder holds a database that is nearly full; MySQLDiskGuard is the production one.
type DiskHolder interface {
	Check(ctx context.Context, inst *domain.DatabaseInstance) error
}

// SetHolder makes each pass hold a nearly full database before it uploads and removes anything.
func (s *MySQLBinlogSweep) SetHolder(holder DiskHolder) { s.holder = holder }

// care is a running project's turn: a nearly full one is held first, then its logs are uploaded
// and removed. A turn has no time limit of its own: a long upload runs aside (turnOf).
func (s *MySQLBinlogSweep) care(ctx context.Context, inst *domain.DatabaseInstance) {
	s.holdFirst(ctx, inst)
	if err := s.adapter.lookAtRestoredEvents(ctx, inst); err != nil {
		log.Printf("ERROR: mysql binlog sweep %s: scheduled events off since a restore: %v", inst.ProjectID, err)
	}
	var failed error
	if runningKubeMySQLWithBackups(inst) {
		s.firstBackup(ctx, inst)
		if failed = s.adapter.ShipBinlogs(ctx, inst); failed != nil {
			log.Printf(sweepFailedLog, inst.ProjectID, failed)
		}
		s.watch(ctx, inst, failed)
	}
	if err := s.adapter.PurgeBinlogs(ctx, inst); err != nil {
		log.Printf("ERROR: mysql binlog sweep %s: purge: %v", inst.ProjectID, err)
		failed = err
	}
	s.watchPile(ctx, inst, failed)
}

// holdFirst holds a nearly full database before anything else is done with it. On a completely
// full disk the hold's statements wait, so it has its own short budget.
func (s *MySQLBinlogSweep) holdFirst(ctx context.Context, inst *domain.DatabaseInstance) {
	if s.holder == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, guardTimeout)
	defer cancel()
	if err := s.holder.Check(ctx, inst); err != nil {
		log.Printf("ERROR: mysql binlog sweep %s: hold: %v", inst.ProjectID, err)
	}
}

// firstBackup backs a database never backed up: nothing is uploaded, and so nothing removed,
// until there is a backup to upload after.
func (s *MySQLBinlogSweep) firstBackup(ctx context.Context, inst *domain.DatabaseInstance) {
	cluster, err := s.adapter.kube.GetCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
	if err != nil || !k8s.HasDiskRoom(cluster) {
		return
	}
	if at, _, _ := unstructured.NestedString(cluster.Object, cnpgStatusField, mocoBackupField, "time"); at != "" {
		return
	}
	// The wait is for one server: a restore builds another under the same name, which is asked at once (EXC-1268).
	server := inst.ProjectID + "/" + string(cluster.GetUID())
	s.mu.Lock()
	tried, asked := s.firstTried[server]
	s.mu.Unlock()
	if asked && s.now().Sub(tried) < mysqlFirstBackupRetry {
		return
	}
	if _, err := s.adapter.TriggerManual(ctx, inst); err != nil {
		log.Printf("mysql binlog sweep %s: first backup: %v", inst.ProjectID, err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.firstTried[server] = s.now()
}

// watchPile keeps the staff alert in step with a project whose logs stay.
func (s *MySQLBinlogSweep) watchPile(ctx context.Context, inst *domain.DatabaseInstance, failed error) {
	if s.alerts == nil {
		return
	}
	stuck := failed != nil || s.adapter.binlogBytes(ctx, inst) > mysqlBinlogPile
	breached := stuck && s.now().Sub(s.pileSince(inst.ProjectID)) >= mysqlStuckGrace
	if !stuck {
		s.mu.Lock()
		delete(s.stuckSince, inst.ProjectID)
		s.mu.Unlock()
	}
	change := s.alerts.Track("", mysqlPileMetric+"/"+inst.Namespace, breached, func() domain.Alert {
		now := s.now()
		return domain.Alert{
			ID:       fmt.Sprintf(diskAlertIDFormat, mysqlPileMetric, inst.Namespace, now.UnixNano()),
			Severity: alertSeverityCritical, Timestamp: &domain.FlexTime{Time: now},
			Message: fmt.Sprintf(mysqlPileMessage, inst.ProjectID),
		}
	})
	if s.notifier != nil && (change.Raised != nil || change.Resolved != nil) {
		s.notifier.Notify(ctx, change)
	}
}

// pileSince is when the project's logs were first seen to stay, now if this is the first time.
func (s *MySQLBinlogSweep) pileSince(projectID string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	since, seen := s.stuckSince[projectID]
	if !seen {
		since = s.now()
		s.stuckSince[projectID] = since
	}
	return since
}

// binlogBytes is what the biggest instance's binary logs take, 0 when none can be read.
func (a *MySQLBackupAdapter) binlogBytes(ctx context.Context, inst *domain.DatabaseInstance) int64 {
	cluster, err := a.kube.GetCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
	if err != nil || !k8s.HasDiskRoom(cluster) {
		return 0
	}
	replicas, _, _ := unstructured.NestedInt64(cluster.Object, "spec", mocoReplicasField)
	var largest int64
	for index := range max(replicas, 1) {
		out, err := a.mysqlBatch(ctx, inst.Namespace, k8s.MySQLPodName(inst.Infra, index), mysqlBinlogsSQL)
		if err != nil {
			continue
		}
		var total int64
		for _, line := range strings.Split(out, "\n") {
			fields := strings.Split(line, "\t")
			if len(fields) < 2 {
				continue
			}
			size, err := strconv.ParseInt(fields[1], 10, 64)
			if err == nil {
				total += size
			}
		}
		largest = max(largest, total)
	}
	return largest
}
