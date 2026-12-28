package service

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1378: MOCO reads a backup from a copy, where MySQL marks every scheduled event as a copy's, on or off, so
// after a restore they are all off. The platform changes none of them: an event that runs when it should not
// can charge or mail somebody twice. It names them to the customer until none of them is left so.

const (
	// mysqlEventsLimit bounds the whole look at one project's events.
	mysqlEventsLimit = 30 * time.Second
	// A one-time event's time is in the event's own zone; one that cannot be converted counts as past.
	mysqlOffEventsSQL = "SET NAMES utf8mb4;\nSELECT HEX(EVENT_SCHEMA), HEX(EVENT_NAME), HEX(DEFINER), " +
		"IF(EXECUTE_AT IS NULL, 0, IFNULL(TIMESTAMPDIFF(SECOND, '1970-01-01', CONVERT_TZ(EXECUTE_AT, TIME_ZONE, '+00:00')), 1)) " +
		"FROM information_schema.EVENTS WHERE STATUS = 'REPLICA_SIDE_DISABLED' ORDER BY EVENT_SCHEMA, EVENT_NAME;\n"
	// eventsToCheckRecord keeps those events with the project's cleanup results.
	eventsToCheckRecord = "restore-events-to-check"
)

var errNoEventsLease = errors.New("the scheduled events have no project lease to be stored under")

type offEvent struct {
	DB      string `json:"db"`
	Name    string `json:"name"`
	Definer string `json:"definer"`
	// RunAt is when a one-time event is due, 0 for a recurring one.
	RunAt int64 `json:"runAt,omitempty"`
}

func (e offEvent) sameEvent(other offEvent) bool { return e.DB == other.DB && e.Name == other.Name }

// switchOn keeps the definer: an ALTER EVENT without one hands the event to whoever runs it.
func (e offEvent) switchOn() string {
	at := strings.LastIndex(e.Definer, "@")
	if at < 0 {
		return ""
	}
	return fmt.Sprintf("ALTER DEFINER=%s@%s EVENT %s.%s ENABLE;", quoteMySQLName(e.Definer[:at]),
		quoteMySQLName(e.Definer[at+1:]), quoteMySQLName(e.DB), quoteMySQLName(e.Name))
}

func quoteMySQLName(name string) string { return "`" + strings.ReplaceAll(name, "`", "``") + "`" }

// lookAtRestoredEvents names with the project the events a restore left off: all of them on the first look of
// the restored database, and on later looks those of them that are still off so. A database that is not open yet
// is looked at later, and the cluster stays marked until the first list is stored.
func (a *MySQLBackupAdapter) lookAtRestoredEvents(ctx context.Context, inst *domain.DatabaseInstance) error {
	ctx, cancel := context.WithTimeout(ctx, mysqlEventsLimit)
	defer cancel()
	cluster, err := a.kube.GetCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
	if err != nil {
		return fmt.Errorf(readMySQLClusterOfFailed, inst.ProjectID, err)
	}
	first := k8s.EventsPending(cluster)
	if !first && len(listedEvents(inst.RollbackLog)) == 0 {
		return nil
	}
	if !domain.IsActive(inst.Status) || !k8s.MySQLClusterRestored(cluster) || k8s.ShutForRestore(cluster) {
		return nil
	}
	off, err := a.readOffEvents(ctx, inst.Namespace, cluster)
	if err != nil {
		return err
	}
	// Whatever holds the project read its row before, and would write it back over the list with the mark gone.
	if a.claims == nil {
		return errNoEventsLease
	}
	release, claimed, err := a.claims.Claim(ctx, inst.ProjectID, OperationEventsToCheck)
	if err != nil {
		return fmt.Errorf("hold project %s: %w", inst.ProjectID, err)
	}
	if !claimed {
		return nil // looked at again in a minute
	}
	defer release()
	if err := a.storeEventsToCheck(inst.ProjectID, off, first); err != nil || !first {
		return err
	}
	looked := cluster.GetUID()
	return a.rewriteMySQLCluster(ctx, inst, func(now *unstructured.Unstructured) (*unstructured.Unstructured, bool) {
		// A cluster another restore built meanwhile has its own first look to come.
		if now.GetUID() != looked {
			return now, false
		}
		return k8s.WithoutEventsPending(now)
	})
}

func (a *MySQLBackupAdapter) readOffEvents(ctx context.Context, namespace string, cluster *unstructured.Unstructured) ([]offEvent, error) {
	if a.streamer == nil {
		return nil, errors.New("reading scheduled events needs pod exec, which is not wired")
	}
	pod, err := k8s.MySQLPrimaryPodStrict(cluster)
	if err != nil {
		return nil, err
	}
	out, err := a.mysqlBatch(ctx, namespace, pod, mysqlOffEventsSQL)
	if err != nil {
		return nil, fmt.Errorf("read the scheduled events on %s: %w", pod, err)
	}
	var events []offEvent
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		event, err := parseOffEvent(line)
		if err != nil {
			return nil, fmt.Errorf("unexpected scheduled event row %q: %w", line, err)
		}
		events = append(events, event)
	}
	return events, nil
}

func parseOffEvent(line string) (offEvent, error) {
	fields := strings.Split(line, "\t")
	if len(fields) != 4 {
		return offEvent{}, fmt.Errorf("%d fields", len(fields))
	}
	var names [3]string
	for i := range names {
		raw, err := hex.DecodeString(fields[i])
		if err != nil {
			return offEvent{}, err
		}
		names[i] = string(raw)
	}
	runAt, err := strconv.ParseInt(fields[3], 10, 64)
	return offEvent{DB: names[0], Name: names[1], Definer: names[2], RunAt: runAt}, err
}

func isEventsToCheck(r provisioner.CleanupResult) bool { return r.Name == eventsToCheckRecord }

func listedEvents(rollbackLog string) []offEvent {
	for _, record := range parseRollbackLog(rollbackLog) {
		var events []offEvent
		if isEventsToCheck(record) && json.Unmarshal([]byte(record.ForFailure), &events) == nil {
			return events
		}
	}
	return nil
}

// storeEventsToCheck writes the list with a running project: a restore that holds it writes the record it read
// before, and would write over this one.
func (a *MySQLBackupAdapter) storeEventsToCheck(projectID string, off []offEvent, first bool) error {
	if a.instances == nil {
		return ErrProjectRegistrarNotConfigured
	}
	row, err := a.instances.FindByProjectID(projectID)
	if err != nil {
		return fmt.Errorf(readProjectFailed, projectID, err)
	}
	// Deleted while its database was read.
	if row == nil {
		return fmt.Errorf(readProjectFailed, projectID, storage.ErrProjectNotFound)
	}
	if !domain.IsActive(row.Status) {
		return fmt.Errorf(namedFormat, storage.ErrProjectStatusChanged, projectID)
	}
	had := listedEvents(row.RollbackLog)
	if !first {
		off = slices.DeleteFunc(off, func(e offEvent) bool { return !slices.ContainsFunc(had, e.sameEvent) })
	}
	if slices.Equal(had, off) {
		return nil
	}
	records := slices.DeleteFunc(parseRollbackLog(row.RollbackLog), isEventsToCheck)
	if len(off) > 0 {
		listed, err := json.Marshal(off)
		if err != nil {
			return fmt.Errorf("name the events to check: %w", err)
		}
		records = append(records, provisioner.CleanupResult{Name: eventsToCheckRecord, OK: true, ForFailure: string(listed)})
	}
	log, err := encodeRecords(records)
	if err != nil {
		return err
	}
	return a.instances.RecordRollbackRetry(projectID, log, row.FailureReason, row.Status)
}

// EventsToCheck are the scheduled events off since the last restore, as they read at now.
func EventsToCheck(rollbackLog string, now time.Time) []domain.EventToCheck {
	var shown []domain.EventToCheck
	for _, e := range listedEvents(rollbackLog) {
		shown = append(shown, domain.EventToCheck{Name: e.DB + "." + e.Name, Definer: e.Definer, SwitchOn: e.switchOn(),
			RunsAtOnce: e.RunAt > 0 && e.RunAt <= now.Unix()})
	}
	return shown
}
