package service

import (
	"context"
	"errors"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Apps reach their databases directly, so the platform's API never sees that
// use. The sweep reads the work the database's clients did and compares it
// with the reading it stored before (EXC-588, EXC-1170).

// EngineActivityReader reads the work a project's clients have done, platform
// users excluded, as a value that changes when they did more.
type EngineActivityReader interface {
	ClientWork(ctx context.Context, inst *domain.DatabaseInstance) (int64, error)
}

// DatabaseWorkCounters keeps the last reading per project.
type DatabaseWorkCounters = storage.DatabaseWorkStore

// MySQLWorkReader reads a MySQL project's client work counters, on MOCO or
// on a single host.
type MySQLWorkReader interface {
	ClientWork(ctx context.Context, namespace, projectID string) (int64, error)
}

var (
	_ MySQLWorkReader = (*provisioner.MySQLProvisioner)(nil)
	_ MySQLWorkReader = (*provisioner.DockerMySQLProvisioner)(nil)
)

// MySQLEngineActivity reads a MySQL project's client work from its server.
type MySQLEngineActivity struct{ mysql MySQLWorkReader }

// NewMySQLEngineActivity reads through the engine's MySQL provisioner.
func NewMySQLEngineActivity(mysql MySQLWorkReader) *MySQLEngineActivity {
	return &MySQLEngineActivity{mysql: mysql}
}

// ClientWork is the project's client work summed over its instances.
func (m *MySQLEngineActivity) ClientWork(ctx context.Context, inst *domain.DatabaseInstance) (int64, error) {
	return m.mysql.ClientWork(ctx, inst.Namespace, inst.ProjectID)
}

type engineActivitySource struct {
	reader   EngineActivityReader
	counters DatabaseWorkCounters
	// whenDue reads only a project the sweep would otherwise warn or pause,
	// and one with no reading to compare with yet.
	whenDue bool
}

// SetEngineActivity makes the sweep judge an engine's projects by their
// database's client work. An engine listed in noPlatformSignal without a
// reader is never paused for idleness.
func (s *IdlePauseScheduler) SetEngineActivity(engine domain.DatabaseType, reader EngineActivityReader, counters DatabaseWorkCounters) {
	s.setEngineActivity(engine, engineActivitySource{reader: reader, counters: counters})
}

// SetEngineActivityWhenDue is SetEngineActivity reading only the projects due
// a warning or a pause. Client work between two readings keeps the project from
// the later one, so it can only be paused later than its idle time, not sooner.
func (s *IdlePauseScheduler) SetEngineActivityWhenDue(engine domain.DatabaseType, reader EngineActivityReader, counters DatabaseWorkCounters) {
	s.setEngineActivity(engine, engineActivitySource{reader: reader, counters: counters, whenDue: true})
}

func (s *IdlePauseScheduler) setEngineActivity(engine domain.DatabaseType, source engineActivitySource) {
	if s.engineActivity == nil {
		s.engineActivity = map[domain.DatabaseType]engineActivitySource{}
	}
	s.engineActivity[engine] = source
}

// noPlatformSignal are the engines never judged by the platform's signal alone.
var noPlatformSignal = map[domain.DatabaseType]bool{domain.MySQL: true}

// withEngineActivity folds the database's own reading into the project's
// activity. False means there is no signal to judge the project by.
func (s *IdlePauseScheduler) withEngineActivity(ctx context.Context, inst *domain.DatabaseInstance, row domain.ProjectActivity, seen bool, pauseAfterDays int, now time.Time) (domain.ProjectActivity, bool, bool) {
	engine := inst.DBType
	if engine == "" {
		engine = domain.PostgreSQL
	}
	source, wired := s.engineActivity[engine]
	if !wired {
		return row, seen, !noPlatformSignal[engine]
	}
	previous, known, err := source.counters.DatabaseWork(ctx, inst.ProjectID)
	if err != nil {
		s.logger.Printf("idle-pause: last client work of %s: %v", inst.ProjectID, err)
		return row, seen, false
	}
	if source.whenDue && known && !warningOrPauseDue(inst, row, seen, pauseAfterDays, now) {
		return row, seen, true
	}
	work, err := source.reader.ClientWork(ctx, inst)
	if errors.Is(err, errNothingToRead) {
		return row, seen, true
	}
	if err != nil {
		s.logger.Printf("idle-pause: read the client work of %s: %v", inst.ProjectID, err)
		return row, seen, false
	}
	if known && previous == work {
		return row, seen, true
	}
	// More work, a restart or reset, or a first reading. The reading is stored
	// only once recorded as activity, so none is lost.
	seenBy := domain.ActivitySourceDatabase.String()
	if err := s.activity.TouchProjectActivity(ctx, inst.ProjectID, seenBy, now); err != nil {
		s.logger.Printf("idle-pause: record database activity of %s: %v", inst.ProjectID, err)
		return row, seen, false
	}
	if err := source.counters.SaveDatabaseWork(ctx, inst.ProjectID, work, now); err != nil {
		s.logger.Printf("idle-pause: store the client work of %s: %v", inst.ProjectID, err)
	}
	return domain.ProjectActivity{ProjectID: inst.ProjectID, LastSeenAt: now, LastSeenSource: seenBy}, true, true
}

// warningOrPauseDue is whether the recorded activity alone would have the sweep
// warn the project or pause it.
func warningOrPauseDue(inst *domain.DatabaseInstance, row domain.ProjectActivity, seen bool, pauseAfterDays int, now time.Time) bool {
	lastSeen, ok := effectiveLastSeen(inst, row, seen)
	return ok && now.Sub(lastSeen) >= time.Duration(pauseAfterDays-1)*idleDay
}
