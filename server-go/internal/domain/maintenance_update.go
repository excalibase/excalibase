package domain

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// DefaultMaintenanceWindow is when a database with no window of its own is
// updated: Sunday 02:00 UTC for two hours (EXC-751).
const (
	DefaultMaintenanceWindow          = "sunday 02:00"
	DefaultMaintenanceDurationMinutes = 120
)

// Outcomes of an automatic maintenance update.
const (
	MaintenanceRunning = "RUNNING"
	// MaintenanceCompleted: the database serves on the new image.
	MaintenanceCompleted = "COMPLETED"
	// MaintenanceRolledBack: the new image did not come up healthy and the
	// old one was put back.
	MaintenanceRolledBack = "ROLLED_BACK"
	// MaintenanceFailed: the update stopped somewhere it could not settle by
	// itself; Error says what to look at.
	MaintenanceFailed = "FAILED"
)

// MaintenanceUpdate is one automatic patch update of a project's database and
// how it ended.
type MaintenanceUpdate struct {
	ID        string `json:"id"`
	ProjectID string `json:"projectId"`
	Engine    string `json:"engine"`
	// Major is the major version both images belong to; an update never
	// changes it.
	Major     string `json:"major"`
	FromImage string `json:"fromImage"`
	ToImage   string `json:"toImage"`
	Status    string `json:"status"`
	// Window is the start of the maintenance window occurrence the run
	// belongs to, so one window never runs a project twice.
	Window     time.Time  `json:"window"`
	Error      string     `json:"error,omitempty"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}

// Finished reports whether the run has ended, whichever way.
func (u MaintenanceUpdate) Finished() bool { return u.Status != MaintenanceRunning }

// ErrMaintenanceSlot refuses a window that is not "<day> HH:MM" with a
// positive duration of at most a day.
var ErrMaintenanceSlot = errors.New("invalid maintenance window")

var maintenanceSlotPattern = regexp.MustCompile(`^([a-z]+) ([0-9]{1,2}):([0-9]{2})$`)

var weekdayByName = map[string]time.Weekday{
	"sunday": time.Sunday, "monday": time.Monday, "tuesday": time.Tuesday, "wednesday": time.Wednesday,
	"thursday": time.Thursday, "friday": time.Friday, "saturday": time.Saturday,
}

// MaintenanceSlot is a weekly window in UTC.
type MaintenanceSlot struct {
	Weekday  time.Weekday
	Hour     int
	Minute   int
	Duration time.Duration
}

// ParseMaintenanceSlot reads a stored window ("sunday 02:00", canonical
// spelling) and its length in minutes. Empty values mean the default window.
func ParseMaintenanceSlot(window string, durationMinutes int) (MaintenanceSlot, error) {
	if strings.TrimSpace(window) == "" && durationMinutes == 0 {
		window, durationMinutes = DefaultMaintenanceWindow, DefaultMaintenanceDurationMinutes
	}
	match := maintenanceSlotPattern.FindStringSubmatch(strings.ToLower(strings.TrimSpace(window)))
	if match == nil {
		return MaintenanceSlot{}, fmt.Errorf("%w: %q", ErrMaintenanceSlot, window)
	}
	day, known := weekdayByName[match[1]]
	hour, _ := strconv.Atoi(match[2])
	minute, _ := strconv.Atoi(match[3])
	if !known || hour > 23 || minute > 59 || durationMinutes < 1 || durationMinutes > 24*60 {
		return MaintenanceSlot{}, fmt.Errorf("%w: %q for %d minutes", ErrMaintenanceSlot, window, durationMinutes)
	}
	return MaintenanceSlot{Weekday: day, Hour: hour, Minute: minute, Duration: time.Duration(durationMinutes) * time.Minute}, nil
}

// Occurrence is the start of the window now falls in; false outside it. The
// start is the same for every instant of one window, so it names the window.
func (s MaintenanceSlot) Occurrence(now time.Time) (time.Time, bool) {
	now = now.UTC()
	// A window of up to a day can have started yesterday: look back to the
	// previous start as well as today's.
	for daysBack := 0; daysBack <= 1; daysBack++ {
		day := now.AddDate(0, 0, -daysBack)
		if day.Weekday() != s.Weekday {
			continue
		}
		start := time.Date(day.Year(), day.Month(), day.Day(), s.Hour, s.Minute, 0, 0, time.UTC)
		if !now.Before(start) && now.Before(start.Add(s.Duration)) {
			return start, true
		}
	}
	return time.Time{}, false
}

// RunnableOccurrence is the start of the window now falls in when at least
// budget of it is left for a roll and its rollback; false otherwise.
func (s MaintenanceSlot) RunnableOccurrence(now time.Time, budget time.Duration) (time.Time, bool) {
	start, open := s.Occurrence(now)
	if !open || start.Add(s.Duration).Sub(now.UTC()) < budget {
		return time.Time{}, false
	}
	return start, true
}

// NextStart is when the next update may run, in UTC: the open window's own
// start while at least budget of it is left, else the first opening after now.
func (s MaintenanceSlot) NextStart(now time.Time, budget time.Duration) time.Time {
	if start, runnable := s.RunnableOccurrence(now, budget); runnable {
		return start
	}
	now = now.UTC()
	start := time.Date(now.Year(), now.Month(), now.Day(), s.Hour, s.Minute, 0, 0, time.UTC)
	start = start.AddDate(0, 0, (int(s.Weekday)-int(start.Weekday())+7)%7)
	if !start.After(now) {
		start = start.AddDate(0, 0, 7)
	}
	return start
}

// TakesPartInMaintenance: every database takes part in the automatic patch
// updates unless its owner opted out. A database with no setting takes part.
func TakesPartInMaintenance(inst *DatabaseInstance) bool {
	return inst.AutoMinorVersionUpgrade == nil || *inst.AutoMinorVersionUpgrade
}

// UpdatesRun: the automatic updates act on this database. It takes part, is
// active Postgres on Kubernetes, and is not MySQL (MOCO), DocumentDB or
// single-host, which are left to their own paths.
func UpdatesRun(inst *DatabaseInstance) bool {
	onKubernetes := inst.DeploymentMode == "" || inst.DeploymentMode == ModeK8s
	return TakesPartInMaintenance(inst) && onKubernetes && inst.DBType == PostgreSQL && !inst.DocumentDB && !inst.NoDatabase &&
		inst.PostgresVersion != "" && inst.Status == string(StatusActive)
}

// MaintenanceSkip is why the automatic updates last left a database alone, so
// its owner can see why it is not updated.
type MaintenanceSkip struct {
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
}
