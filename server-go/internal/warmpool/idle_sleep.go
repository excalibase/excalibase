package warmpool

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// ServerlessDB is a one-instance serverless database of an ACTIVE project with
// a public Service, awake or asleep.
type ServerlessDB struct {
	DB      Database
	Asleep  bool
	Service string
	Port    int
	// WakerNode is the server whose waker answers the public Service, if any.
	WakerNode string
}

// ServerlessList is the serverless databases the sleep loop looks after, and
// the projects that could not be read this pass.
type ServerlessList struct {
	DBs     []ServerlessDB
	Skipped map[string]bool
}

// ServerlessSource lists the serverless databases the sleep loop looks after.
type ServerlessSource interface {
	Serverless(ctx context.Context) (ServerlessList, error)
}

// ActivitySampler reads a database's activity.
type ActivitySampler interface {
	Sample(ctx context.Context, namespace, pod string) (ActivitySample, error)
}

// SleepActions is the pool's sleep.
type SleepActions interface {
	SleepWarm(ctx context.Context, db Database) error
}

// SleepRoutes is the route table the sleep loop writes.
type SleepRoutes interface {
	PutWakerRoute(ctx context.Context, route storage.WakerRoute) error
	WakerRoutes(ctx context.Context) ([]storage.WakerRoute, error)
	WakerRouteOf(ctx context.Context, projectID string) (storage.WakerRoute, error)
	MarkWakerRouteAsleep(ctx context.Context, projectID string) error
	DeleteWakerRoute(ctx context.Context, projectID string) error
}

// SleepLoopConfig is what the sleep loop runs on.
type SleepLoopConfig struct {
	Source   ServerlessSource
	Activity ActivitySampler
	Tracker  *IdleTracker
	Pool     SleepActions
	Routes   SleepRoutes
	Public   PublicRouter
	Clusters ClusterReader
	Disks    DiskInspector
	Leader   Leader
	// Held reports whether an operation holds the database awake.
	Held func(ctx context.Context, projectID string) (bool, error)
	// IdleAfter is how long a database goes without client work before it sleeps.
	IdleAfter time.Duration
	// ListenWait bounds the wait for the waker to listen on a port.
	ListenWait time.Duration
	ListenPoll time.Duration
	// WakeGrace is how long a database found awake behind a route that says
	// asleep is left to its wake before the port is given back; zero means
	// defaultWakeGrace. A wake lifts the fence early and then waits for Postgres
	// and the watchers, so the pass must not drop the route under it.
	WakeGrace time.Duration
	Now       func() time.Time
	// PassGap is the longest pause between two passes that still counts as
	// watching; zero means defaultPassGap.
	PassGap time.Duration
}

// defaultWakeGrace outlasts the waker's 90 s hold and a wake's own waits.
const defaultWakeGrace = 5 * time.Minute

// SleepLoop puts idle serverless databases to sleep behind the waker (EXC-995),
// and keeps each one's public port where its state says: on the waker while it
// sleeps, on the database while it is awake.
type SleepLoop struct {
	cfg SleepLoopConfig
	// wakingSince is when the pass first found a database awake behind a route
	// that says asleep. Only the pass reads and writes it.
	wakingSince map[string]time.Time
	// lookedAt is when the last pass that could look ended.
	lookedAt time.Time
}

// defaultPassGap is two of the server's one-minute passes.
const defaultPassGap = 2 * time.Minute

// SleepReport is what one pass did.
type SleepReport struct {
	Led    bool
	Slept  []string
	Failed []error
}

// NewSleepLoop returns the sleep loop.
func NewSleepLoop(cfg SleepLoopConfig) (*SleepLoop, error) {
	if cfg.Source == nil || cfg.Activity == nil || cfg.Tracker == nil || cfg.Pool == nil || cfg.Routes == nil ||
		cfg.Public == nil || cfg.Clusters == nil || cfg.Disks == nil || cfg.Leader == nil || cfg.Held == nil {
		return nil, errors.New("warmpool: the sleep loop needs every collaborator")
	}
	if cfg.IdleAfter <= 0 || cfg.ListenWait <= 0 || cfg.ListenPoll <= 0 {
		return nil, errors.New("warmpool: the sleep loop needs idle minutes and a listen wait")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.WakeGrace <= 0 {
		cfg.WakeGrace = defaultWakeGrace
	}
	if cfg.PassGap <= 0 {
		cfg.PassGap = defaultPassGap
	}
	return &SleepLoop{cfg: cfg, wakingSince: map[string]time.Time{}}, nil
}

// Start runs a pass now and then every interval, and returns the stop function.
func (l *SleepLoop) Start(ctx context.Context, every time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			report := l.Pass(ctx)
			for _, err := range report.Failed {
				log.Printf("ERROR: serverless sleep: %v", err)
			}
			if len(report.Slept) > 0 {
				log.Printf("serverless sleep: %d idle databases put to sleep", len(report.Slept))
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return cancel
}

// Pass looks at every serverless database once.
func (l *SleepLoop) Pass(ctx context.Context) SleepReport {
	var report SleepReport
	leading, err := l.cfg.Leader.IsLeader(ctx)
	if err != nil || !leading {
		if err != nil {
			report.Failed = append(report.Failed, fmt.Errorf("leadership: %w", err))
		}
		l.forgetIdle()
		return report
	}
	report.Led = true
	list, err := l.cfg.Source.Serverless(ctx)
	if err != nil {
		report.Failed = append(report.Failed, err)
		l.forgetIdle()
		return report
	}
	// After a pause (the store hung, the pass did not run) nothing was seen.
	if !l.lookedAt.IsZero() && l.cfg.Now().Sub(l.lookedAt) >= l.cfg.PassGap {
		l.forgetIdle()
	}
	defer func() { l.lookedAt = l.cfg.Now() }()
	if err := l.dropUnlisted(ctx, list); err != nil {
		report.Failed = append(report.Failed, err)
	}
	awake := map[string]bool{}
	for _, db := range list.DBs {
		if !db.Asleep {
			awake[db.DB.ProjectID] = true
		}
		slept, err := l.look(ctx, db)
		if err != nil {
			report.Failed = append(report.Failed, fmt.Errorf("%s: %w", db.DB.ProjectID, err))
		}
		if slept {
			report.Slept = append(report.Slept, db.DB.ProjectID)
		}
	}
	l.cfg.Tracker.Retain(awake)
	return report
}

// forgetIdle starts every database's idle time again: what happened while the
// pass could not look is unknown, and a hold may not be renewed yet.
func (l *SleepLoop) forgetIdle() { l.cfg.Tracker.Retain(nil) }

// dropUnlisted gives back the port of a route whose project is no longer a
// listed serverless database (deleted, paused, made always-on) and drops the
// route. A project not read this pass keeps its route.
func (l *SleepLoop) dropUnlisted(ctx context.Context, list ServerlessList) error {
	routes, err := l.cfg.Routes.WakerRoutes(ctx)
	if err != nil {
		return err
	}
	listed := map[string]bool{}
	for _, db := range list.DBs {
		listed[db.DB.ProjectID] = true
	}
	var errs []error
	for _, route := range routes {
		if listed[route.ProjectID] || list.Skipped[route.ProjectID] {
			continue
		}
		err := l.cfg.Public.RoutePublicDBServiceToDatabase(ctx, route.Namespace, route.Service, readWriteService(route.Cluster))
		if err == nil {
			err = l.cfg.Routes.DeleteWakerRoute(ctx, route.ProjectID)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: drop its route: %w", route.ProjectID, err))
		}
	}
	return errors.Join(errs...)
}

// look reads the database's Cluster again before it acts: the pass's snapshot
// can be minutes old by the time it reaches a database, and a wake may have
// finished since. A Cluster that cannot be read moves nothing.
func (l *SleepLoop) look(ctx context.Context, db ServerlessDB) (bool, error) {
	cluster, err := l.cfg.Clusters.GetCRD(ctx, k8s.CNPGClusterGVR, db.DB.Namespace, db.DB.Cluster)
	if err != nil {
		return false, fmt.Errorf("read its cluster: %w", err)
	}
	db.Asleep = k8s.ClusterWarmFenced(cluster)
	route, err := l.cfg.Routes.WakerRouteOf(ctx, db.DB.ProjectID)
	routed := err == nil
	if err != nil && !errors.Is(err, storage.ErrNoWakerRoute) {
		return false, err
	}
	if db.Asleep {
		delete(l.wakingSince, db.DB.ProjectID)
		return false, l.keepOnWaker(ctx, db, route, routed)
	}
	if routed {
		return false, l.settleAwake(ctx, db, route)
	}
	delete(l.wakingSince, db.DB.ProjectID)
	if held, err := l.held(ctx, db.DB.ProjectID); held || err != nil {
		return false, err
	}
	if !l.idle(ctx, db) {
		return false, nil
	}
	return l.sleep(ctx, db)
}

// held: an operation keeps the database awake, and its idle time starts again after.
func (l *SleepLoop) held(ctx context.Context, projectID string) (bool, error) {
	held, err := l.cfg.Held(ctx, projectID)
	if held || err != nil {
		l.cfg.Tracker.Unreadable(projectID, l.cfg.Now())
	}
	return held, err
}

// settleAwake gives the port back of an awake database that still has a route,
// unless its wake is still running: the route says asleep until the waker
// records the wake, and dropping it would fail the client that started it.
func (l *SleepLoop) settleAwake(ctx context.Context, db ServerlessDB, route storage.WakerRoute) error {
	if route.State == storage.WakerRouteAsleep {
		since, waking := l.wakingSince[db.DB.ProjectID]
		if !waking {
			l.wakingSince[db.DB.ProjectID] = l.cfg.Now()
			return nil
		}
		if l.cfg.Now().Sub(since) < l.cfg.WakeGrace {
			return nil
		}
	}
	delete(l.wakingSince, db.DB.ProjectID)
	return l.giveBack(ctx, db)
}

func (l *SleepLoop) idle(ctx context.Context, db ServerlessDB) bool {
	now := l.cfg.Now()
	sample, err := l.cfg.Activity.Sample(ctx, db.DB.Namespace, db.DB.Pod)
	if err != nil {
		log.Printf("serverless sleep: read %s's activity: %v", db.DB.ProjectID, err)
		l.cfg.Tracker.Unreadable(db.DB.ProjectID, now)
		return false
	}
	return l.cfg.Tracker.Observe(db.DB.ProjectID, sample, now) >= l.cfg.IdleAfter
}

// sleep routes the port to the waker, takes a second reading of the database's
// activity, then sleeps it; a database that worked in between, or a sleep that
// left it awake, gets the port straight back. It reports whether it slept.
func (l *SleepLoop) sleep(ctx context.Context, db ServerlessDB) (bool, error) {
	node, err := l.cfg.Disks.DiskNode(ctx, db.DB.Disk())
	if err != nil {
		return false, err
	}
	if err := l.routeToWaker(ctx, db, node, storage.WakerRoute{}, false); err != nil {
		return false, err
	}
	// Until the Service pointed at the waker clients kept connecting straight to
	// the database, so what the first reading saw can be out of date.
	if !l.idle(ctx, db) {
		return false, l.giveBack(ctx, db)
	}
	sleepErr := l.cfg.Pool.SleepWarm(ctx, db.DB)
	if errors.Is(sleepErr, ErrHeld) {
		return false, l.giveBack(ctx, db)
	}
	if sleepErr != nil && !l.fenced(ctx, db) {
		return false, errors.Join(sleepErr, l.giveBack(ctx, db))
	}
	return true, errors.Join(sleepErr, l.cfg.Routes.MarkWakerRouteAsleep(ctx, db.DB.ProjectID))
}

func (l *SleepLoop) keepOnWaker(ctx context.Context, db ServerlessDB, route storage.WakerRoute, routed bool) error {
	node, err := l.cfg.Disks.DiskNode(ctx, db.DB.Disk())
	if err != nil {
		return err
	}
	if routed && route.State == storage.WakerRouteAsleep && route.Node == node && route.Port == db.Port && db.WakerNode == node {
		return nil
	}
	if err := l.routeToWaker(ctx, db, node, route, routed); err != nil {
		return err
	}
	err = l.cfg.Routes.MarkWakerRouteAsleep(ctx, db.DB.ProjectID)
	if errors.Is(err, storage.ErrNoWakerRoute) {
		return nil
	}
	return err
}

// routeToWaker records the route, waits for the server's waker to listen on the
// port, and points the public Service at it. Any failure leaves no route.
func (l *SleepLoop) routeToWaker(ctx context.Context, db ServerlessDB, node string, route storage.WakerRoute, routed bool) error {
	if !routed || route.Node != node || route.Port != db.Port || route.State == storage.WakerRouteAwake {
		err := l.cfg.Routes.PutWakerRoute(ctx, storage.WakerRoute{
			ProjectID: db.DB.ProjectID, Node: node, Port: db.Port,
			Namespace: db.DB.Namespace, Cluster: db.DB.Cluster, Service: db.Service,
		})
		if err != nil {
			return err
		}
	}
	listening, err := l.waitListening(ctx, db.DB.ProjectID)
	if err == nil {
		err = l.cfg.Public.RoutePublicDBServiceToWaker(ctx, db.DB.Namespace, db.Service, node, listening.WakerAddress)
	}
	if err != nil {
		return errors.Join(err, l.giveBack(ctx, db))
	}
	return nil
}

func (l *SleepLoop) waitListening(ctx context.Context, projectID string) (storage.WakerRoute, error) {
	deadline := time.Now().Add(l.cfg.ListenWait)
	for {
		route, err := l.cfg.Routes.WakerRouteOf(ctx, projectID)
		if err != nil {
			return storage.WakerRoute{}, err
		}
		if route.ListeningAt != nil && route.WakerAddress != "" {
			return route, nil
		}
		if time.Now().After(deadline) {
			return storage.WakerRoute{}, fmt.Errorf("no waker listens on %s's port on %s", projectID, route.Node)
		}
		select {
		case <-ctx.Done():
			return storage.WakerRoute{}, ctx.Err()
		case <-time.After(l.cfg.ListenPoll):
		}
	}
}

// giveBack points the public Service at the database and drops the route.
func (l *SleepLoop) giveBack(ctx context.Context, db ServerlessDB) error {
	if err := l.cfg.Public.RoutePublicDBServiceToDatabase(ctx, db.DB.Namespace, db.Service, readWriteService(db.DB.Cluster)); err != nil {
		return err
	}
	return l.cfg.Routes.DeleteWakerRoute(ctx, db.DB.ProjectID)
}

// fenced reports whether the database's Cluster is asleep; unreadable counts
// as asleep, so the port stays on the waker until the next pass reads it.
func (l *SleepLoop) fenced(ctx context.Context, db ServerlessDB) bool {
	cluster, err := l.cfg.Clusters.GetCRD(ctx, k8s.CNPGClusterGVR, db.DB.Namespace, db.DB.Cluster)
	return err != nil || k8s.ClusterWarmFenced(cluster)
}
