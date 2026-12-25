package service

import (
	"context"
	"fmt"
	"log"
	"maps"
	"slices"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// EXC-1202: the stored status says what a database was asked to be, so a database whose copies are all gone
// kept reading as running. The metrics loop already looks at every running database. A database whose primary does not serve
// for downAfterReadings of those looks is down; one that could not be looked at for unknownAfterReadings is
// unknown. Each is an open alert until a copy is up or the database is not meant to run, and the open alerts
// are the one place every read takes the state from.

// databaseDownMetric is the alert a database with no copy up has open.
const databaseDownMetric = "databaseDown"

// databaseUnknownMetric is the alert a database that cannot be read has open.
const databaseUnknownMetric = "databaseStateUnknown"

// unknownAfterReadings is how many looks in a row must fail; one refused call to the cluster is not news.
const unknownAfterReadings = 3

// downAfterReadings is how many looks in a row, one a minute, must find no copy up. A restart, a failover and
// a pod moving to another server are shorter.
const downAfterReadings = 5

// changeGrace is how long after the platform changed a database's cluster "no copy up" is not counted: a
// resize, a plan change or an upgrade may keep every copy down longer than an outage is allowed to look.
const changeGrace = 30 * time.Minute

// databaseContainerNames are the containers that are the database itself: Postgres and mysqld.
var databaseContainerNames = []string{postgresContainer, mysqlContainer}

// ClusterLook is what a database's cluster says about why no copy may be up.
type ClusterLook struct {
	// Asleep is a cluster that runs no copy on purpose.
	Asleep bool
	// ChangedAt is when the platform last changed what the cluster runs; zero when it never said.
	ChangedAt time.Time
}

// DatabaseLook reads a database's cluster.
type DatabaseLook func(ctx context.Context, inst *domain.DatabaseInstance) (ClusterLook, error)

// DatabaseDownWatch raises and ends the alert. The count of looks is the sampling replica's own: a new leader
// starts it again, which only delays a new alert, and an open one stays open until a copy is seen up.
type DatabaseDownWatch struct {
	alerts   *AlertingService
	look     DatabaseLook
	now      func() time.Time
	notifier AlertNotifier
	misses   map[string]int
	blind    map[string]int
}

func NewDatabaseDownWatch(alerts *AlertingService, look DatabaseLook, now func() time.Time) *DatabaseDownWatch {
	return &DatabaseDownWatch{alerts: alerts, look: look, now: now, misses: map[string]int{}, blind: map[string]int{}}
}

// SetNotifier tells staff of every database that goes down; without one it is only recorded.
func (w *DatabaseDownWatch) SetNotifier(notifier AlertNotifier) { w.notifier = notifier }

// DatabaseStates is the state of each database that does not show as running: domain.DatabaseDown, or
// domain.DatabaseUnknown, which wins because an old "down" is not something that can still be read.
func (s *AlertingService) DatabaseStates(ctx context.Context) (map[string]string, error) {
	open, err := s.openStateAlerts(ctx)
	if err != nil {
		return nil, err
	}
	states := map[string]string{}
	for projectID := range open[databaseDownMetric] {
		states[projectID] = domain.DatabaseDown
	}
	for projectID := range open[databaseUnknownMetric] {
		states[projectID] = domain.DatabaseUnknown
	}
	return states, nil
}

// openStateAlerts reads the open down and unknown alerts, by metric and project.
func (s *AlertingService) openStateAlerts(ctx context.Context) (map[string]map[string]domain.Alert, error) {
	alerts, err := s.readOpenAlerts(ctx)
	if err != nil {
		return nil, err
	}
	open := map[string]map[string]domain.Alert{databaseDownMetric: {}, databaseUnknownMetric: {}}
	for _, alert := range alerts {
		if byProject, ours := open[alert.Metric]; ours && alert.ProjectID != "" && !alert.Resolved {
			byProject[alert.ProjectID] = alert
		}
	}
	return open, nil
}

// readOpenAlerts is every open alert. A table that cannot be read is an error, not "none".
func (s *AlertingService) readOpenAlerts(ctx context.Context) ([]domain.Alert, error) {
	if s.store == nil {
		return s.GetActiveAlerts(), nil
	}
	alerts, err := s.store.GetActiveAlerts(ctx)
	if err != nil {
		return nil, fmt.Errorf("read active alerts: %w", err)
	}
	return alerts, nil
}

// downPass is one round of the loop: the alerts open when it began. A nil pass looks at nothing.
type downPass struct {
	watch *DatabaseDownWatch
	open  map[string]map[string]domain.Alert
}

// meantToRun is a project whose database should have a copy up now.
func meantToRun(inst *domain.DatabaseInstance) bool {
	return inst.Status == string(domain.StatusActive) && !inst.NoDatabase
}

// pass begins a round: it ends what is over because the database is no longer meant to run.
func (w *DatabaseDownWatch) pass(ctx context.Context, instances []*domain.DatabaseInstance) *downPass {
	if w == nil {
		return nil
	}
	open, err := w.alerts.openStateAlerts(ctx)
	if err != nil {
		log.Printf("database down watch: %v", err)
		return nil
	}
	running := make(map[string]bool, len(instances))
	for _, inst := range instances {
		running[inst.ProjectID] = meantToRun(inst)
	}
	pass := &downPass{watch: w, open: open}
	for metric, byProject := range open {
		for projectID := range byProject {
			if !running[projectID] {
				pass.end(metric, projectID)
			}
		}
	}
	for _, counts := range []map[string]int{w.misses, w.blind} {
		maps.DeleteFunc(counts, func(projectID string, _ int) bool { return !running[projectID] })
	}
	return pass
}

func (p *downPass) end(metric, projectID string) {
	if alert, ok := p.open[metric][projectID]; ok {
		p.watch.alerts.TrackAmong([]domain.Alert{alert}, projectID, metric, false, nil)
		delete(p.open[metric], projectID)
	}
}

// read ends the unknown: the database could be looked at.
func (p *downPass) read(projectID string) {
	delete(p.watch.blind, projectID)
	p.end(databaseUnknownMetric, projectID)
}

// unreadable takes one look that could not be made. It neither ends nor raises a down.
func (p *downPass) unreadable(projectID string) {
	if p == nil {
		return
	}
	if _, told := p.open[databaseUnknownMetric][projectID]; told {
		return
	}
	w := p.watch
	w.blind[projectID]++
	if w.blind[projectID] >= unknownAfterReadings {
		// Not sent to staff: a cluster that does not answer makes every database unknown at once.
		w.raise(projectID, databaseUnknownMetric, alertSeverityWarning, "The state of the database cannot be read")
	}
}

// observe takes one reading of whether a copy of the database is up.
func (p *downPass) observe(ctx context.Context, inst *domain.DatabaseInstance, up bool) {
	if p == nil {
		return
	}
	w := p.watch
	if up {
		p.read(inst.ProjectID)
		delete(w.misses, inst.ProjectID)
		p.end(databaseDownMetric, inst.ProjectID)
		return
	}
	_, told := p.open[databaseDownMetric][inst.ProjectID]
	if inst.DeploymentMode != domain.ModeDocker && !p.expectedUp(ctx, inst, told) {
		return
	}
	p.read(inst.ProjectID)
	if told {
		return
	}
	w.misses[inst.ProjectID]++
	if w.misses[inst.ProjectID] >= downAfterReadings {
		p.raiseDown(ctx, inst.ProjectID)
	}
}

// expectedUp asks the cluster why no copy is up, and says whether the look counts. A sleeping database is not
// down, and one just changed is not counted yet; neither keeps a count, so a wake has its own looks.
func (p *downPass) expectedUp(ctx context.Context, inst *domain.DatabaseInstance, told bool) bool {
	w := p.watch
	look, err := w.look(ctx, inst)
	if err != nil {
		log.Printf("database down watch: read the cluster of %s: %v", inst.ProjectID, err)
		p.unreadable(inst.ProjectID)
		return false
	}
	changing := !told && w.now().Sub(look.ChangedAt) < changeGrace
	if !look.Asleep && !changing {
		return true
	}
	p.read(inst.ProjectID)
	delete(w.misses, inst.ProjectID)
	if look.Asleep {
		p.end(databaseDownMetric, inst.ProjectID)
	}
	return false
}

// raiseDown opens the alert. The customer reads it as stored; the mail to staff names the project.
func (p *downPass) raiseDown(ctx context.Context, projectID string) {
	w := p.watch
	change := w.raise(projectID, databaseDownMetric, alertSeverityCritical, "The database is down: its primary copy is not running")
	if w.notifier == nil || change.Raised == nil {
		return
	}
	toStaff := *change.Raised
	toStaff.Message = fmt.Sprintf("The database of project %s is down: its primary copy is not running", projectID)
	w.notifier.Notify(ctx, AlertChange{Raised: &toStaff})
}

func (w *DatabaseDownWatch) raise(projectID, metric, severity, message string) AlertChange {
	now := w.now()
	return w.alerts.TrackAmong(nil, projectID, metric, true, func() domain.Alert {
		return domain.Alert{
			ID:        fmt.Sprintf(diskAlertIDFormat, metric, projectID, now.UnixNano()),
			Severity:  severity,
			Message:   message,
			Timestamp: &domain.FlexTime{Time: now},
		}
	})
}

// SetDatabaseDownWatch makes every sample also look whether a copy of the database is up.
func (s *MetricsService) SetDatabaseDownWatch(watch *DatabaseDownWatch) { s.down = watch }

// readDatabaseCopies reads the database's containers once, for the memory notice and for the down watch. A
// single host has one container, whose figures the sample just read.
func (s *MetricsService) readDatabaseCopies(ctx context.Context, inst *domain.DatabaseInstance, sample *domain.DatabaseMetrics, pass *downPass) {
	if inst.DeploymentMode == domain.ModeDocker {
		// No health status is a container that could not be read.
		if sample.HealthStatus == "" {
			pass.unreadable(inst.ProjectID)
			return
		}
		pass.observe(ctx, inst, sample.HealthStatus != healthDown)
		return
	}
	states, read := s.databaseContainers(ctx, inst)
	if !read {
		// Without a source or a namespace nothing was asked, so nothing is unknown.
		if s.restarts != nil && inst.Namespace != "" {
			pass.unreadable(inst.ProjectID)
		}
		return
	}
	if s.diskNotices != nil {
		s.diskNotices.MemoryRestarts(ctx, inst, states)
	}
	pass.observe(ctx, inst, databaseServes(states))
}

// databaseServes is whether writes have somewhere to go: the primary's database container is ready. Pods that
// carry no role at all are judged by any copy being ready, rather than all read as down.
func databaseServes(states []k8s.ContainerCrash) bool {
	labelled := slices.ContainsFunc(states, func(state k8s.ContainerCrash) bool { return state.Role != "" })
	return slices.ContainsFunc(states, func(state k8s.ContainerCrash) bool {
		return state.Ready && slices.Contains(databaseContainerNames, state.Container) &&
			(!labelled || state.Role == k8s.PrimaryRole)
	})
}

// ClusterState reads a database's cluster, Postgres or MySQL. A cluster that is gone says nothing.
func ClusterState(client k8s.KubeClient) DatabaseLook {
	return func(ctx context.Context, inst *domain.DatabaseInstance) (ClusterLook, error) {
		gvr, name := k8s.CNPGClusterGVR, ""
		if inst.DBType == domain.MySQL {
			gvr, name = k8s.MOCOClusterGVR, k8s.MySQLClusterName(inst.Infra)
		} else {
			name = inst.Infra.PostgresCluster()
		}
		cluster, err := client.GetCRD(ctx, gvr, inst.Namespace, name)
		if apierrors.IsNotFound(err) {
			return ClusterLook{}, nil
		}
		if err != nil {
			return ClusterLook{}, fmt.Errorf("get the database's cluster: %w", err)
		}
		return ClusterLook{Asleep: gvr == k8s.CNPGClusterGVR && k8s.ClusterAsleep(cluster), ChangedAt: k8s.ClusterChangedAt(cluster)}, nil
	}
}
