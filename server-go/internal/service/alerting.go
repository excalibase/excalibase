package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const alertsHistoryFile = "alerts-history.json"

type AlertingService struct {
	storagePath string
	mu          sync.RWMutex
	active      []domain.Alert
	history     []domain.Alert
	// store, when set, keeps alerts in place of the file (SetStore).
	store AlertStore
	// runs counts, per project and metric, the readings in a row over the line (CheckMetrics).
	runMu sync.Mutex
	runs  map[string]int
	// now stamps alerts; a test sets it.
	now func() time.Time
}

// AlertStore keeps alerts: the platform DB's alerts table. Lists answer newest first.
type AlertStore interface {
	SaveAlert(ctx context.Context, alert *domain.Alert) error
	GetActiveAlerts(ctx context.Context) ([]domain.Alert, error)
	GetActiveAlertsForProject(ctx context.Context, projectID string) ([]domain.Alert, error)
	GetAlertHistory(ctx context.Context, limit int) ([]domain.Alert, error)
}

// maxAlertHistory bounds a history read, as the file kept the last 1000.
const maxAlertHistory = 1000

// SetStore keeps alerts in the table, shared by every replica.
func (s *AlertingService) SetStore(store AlertStore) {
	s.store = store
}

func NewAlertingService(storagePath string) *AlertingService {
	svc := &AlertingService{storagePath: storagePath, now: time.Now}
	svc.loadHistory()
	return svc
}

func (s *AlertingService) AddAlert(alert domain.Alert) {
	s.addAlert(context.Background(), alert)
}

func (s *AlertingService) addAlert(ctx context.Context, alert domain.Alert) {
	if s.store != nil {
		s.save(ctx, alert)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active = append(s.active, alert)
	s.history = append(s.history, alert)
	if len(s.history) > 1000 {
		s.history = s.history[len(s.history)-1000:]
	}
	s.saveHistory()
}

func (s *AlertingService) GetActiveAlerts() []domain.Alert {
	if s.store != nil {
		return oldestFirst(s.store.GetActiveAlerts(context.Background()))
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make([]domain.Alert, 0)
	for _, a := range s.active {
		if !a.Resolved {
			result = append(result, a)
		}
	}
	return result
}

func (s *AlertingService) GetActiveAlertsForProject(projectID string) []domain.Alert {
	if s.store != nil {
		return oldestFirst(s.store.GetActiveAlertsForProject(context.Background(), projectID))
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make([]domain.Alert, 0)
	for _, a := range s.active {
		if a.ProjectID == projectID && !a.Resolved {
			result = append(result, a)
		}
	}
	return result
}

func (s *AlertingService) GetAlertHistory(limit int) []domain.Alert {
	if s.store != nil {
		if limit <= 0 || limit > maxAlertHistory {
			limit = maxAlertHistory
		}
		return oldestFirst(s.store.GetAlertHistory(context.Background(), limit))
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if limit <= 0 || limit > len(s.history) {
		limit = len(s.history)
	}
	start := len(s.history) - limit
	if start < 0 {
		start = 0
	}
	return s.history[start:]
}

// projectHistoryStore is an AlertStore that can read one project's history by itself, so a quiet project
// is not crowded out of a platform-wide page by a busy one.
type projectHistoryStore interface {
	GetAlertHistoryForProject(ctx context.Context, projectID string, limit int) ([]domain.Alert, error)
}

// GetAlertHistoryForProject is the project's alerts, open and resolved, newest first, at most limit of them
// (the whole bounded history when limit is not positive).
func (s *AlertingService) GetAlertHistoryForProject(projectID string, limit int) []domain.Alert {
	if limit <= 0 || limit > maxAlertHistory {
		limit = maxAlertHistory
	}
	if s.store != nil {
		if reader, ok := s.store.(projectHistoryStore); ok {
			alerts, err := reader.GetAlertHistoryForProject(context.Background(), projectID, limit)
			if err != nil {
				log.Printf("alerts: read history of %s: %v", projectID, err)
				return []domain.Alert{}
			}
			return alerts
		}
	}
	all := s.GetAlertHistory(0)
	out := make([]domain.Alert, 0)
	for i := len(all) - 1; i >= 0 && len(out) < limit; i-- {
		if all[i].ProjectID == projectID {
			out = append(out, all[i])
		}
	}
	return out
}

// alertRule is one usage figure checked against its threshold. A figure raises its alert once it has
// been at or over raiseAt for raiseAfter readings in a row, and closes it on the first reading under closeAt.
type alertRule struct {
	metric      string
	label       string
	value       *float64
	raiseAt     float64
	inclusive   bool
	raiseAfter  int
	closeBelow  float64
	messageForm string
	// message is the whole text of a rule that names no figure.
	message   string
	threshold float64
}

// The usage rules (EXC-1144). CPU and memory are over 90% for five readings in a row (a reading is a
// minute), connections at 90% or more of max_connections for three. Each closes once it is under 80%.
const (
	usageAlertThreshold = 90
	usageRaiseAfter     = 5
	usageCloseBelow     = 80
	connectionsRaiseAt  = 90
	connectionsRaise    = 3

	cpuMetric         = "cpuUsagePercent"
	memoryMetric      = "memoryUsagePercent"
	connectionsMetric = "connectionsUsagePercent"
	// strangersMetric is a database full of connections that never signed in, open to any address (EXC-1471).
	strangersMetric  = "connectionsHeldByStrangers"
	strangersMessage = "Connections that never sign in fill the database, so new logins can be refused. Allow only your own addresses to reach its port"
)

func usageRules(metrics *domain.DatabaseMetrics) []alertRule {
	used, strangers := connectionReadings(metrics)
	return []alertRule{
		{metric: cpuMetric, label: "CPU", value: metrics.CPUUsagePercent, raiseAt: usageAlertThreshold,
			raiseAfter: usageRaiseAfter, closeBelow: usageCloseBelow, messageForm: "%s usage at %.1f%%", threshold: usageAlertThreshold},
		{metric: memoryMetric, label: "Memory", value: metrics.MemoryUsagePercent, raiseAt: usageAlertThreshold,
			raiseAfter: usageRaiseAfter, closeBelow: usageCloseBelow, messageForm: "%s usage at %.1f%%", threshold: usageAlertThreshold},
		{metric: connectionsMetric, label: "Connections", value: used, raiseAt: connectionsRaiseAt, inclusive: true,
			raiseAfter: connectionsRaise, closeBelow: usageCloseBelow, messageForm: "%s are %.0f%% used: new connections are refused at 100%%", threshold: connectionsRaiseAt},
		{metric: strangersMetric, message: strangersMessage, value: strangers, raiseAt: connectionsRaiseAt, inclusive: true,
			raiseAfter: connectionsRaise, closeBelow: usageCloseBelow, threshold: connectionsRaiseAt},
	}
}

// connectionReadings feeds one of the two connection alerts with each reading: the customer's own, or the
// strangers'. A warning already open stays until a reading closes it, so a database that fills up with the
// customer's own connections first and with strangers later shows both. No figure is a reading for neither.
func connectionReadings(metrics *domain.DatabaseMetrics) (used, strangers *float64) {
	if metrics.ConnectionsUsedPercent == nil {
		return nil, nil
	}
	if metrics.ConnectionsHeldUnsigned {
		return nil, metrics.ConnectionsUsedPercent
	}
	if metrics.ConnectionsUnsure {
		// A reading at the closing line breaks the row of strangers' readings and closes nothing.
		return metrics.ConnectionsUsedPercent, float64Ptr(usageCloseBelow)
	}
	return metrics.ConnectionsUsedPercent, float64Ptr(0)
}

func (r alertRule) text() string {
	if r.message != "" {
		return r.message
	}
	return fmt.Sprintf(r.messageForm, r.label, *r.value)
}

func (r alertRule) breached() bool {
	if r.inclusive {
		return *r.value >= r.raiseAt
	}
	return *r.value > r.raiseAt
}

// CheckMetrics raises an alert when a figure stays over its line for the rule's readings in a row, and
// resolves it on the first reading under the close line, so a figure that stays high is one alert and a
// spike raises none. A reading that could not be taken (no figure, or a sample that was not available)
// neither counts as high nor breaks the run. The run is kept in memory by the replica that samples: a new
// leader starts it again, which can only delay an alert by a few minutes, never raise a wrong one.
func (s *AlertingService) CheckMetrics(metrics *domain.DatabaseMetrics) {
	if metrics == nil || !metrics.MetricsAvailable {
		return
	}
	active := s.GetActiveAlertsForProject(metrics.ProjectID)
	for _, rule := range usageRules(metrics) {
		if rule.value == nil {
			continue
		}
		open := findAlert(active, rule.metric)
		run := s.nextRun(metrics.ProjectID+"/"+rule.metric, rule.breached())
		switch {
		case open == nil && run >= rule.raiseAfter:
			s.AddAlert(domain.Alert{
				ID:        fmt.Sprintf("%s-%s-%d", rule.metric, metrics.ProjectID, time.Now().UnixNano()),
				ProjectID: metrics.ProjectID,
				Severity:  "WARNING",
				Message:   rule.text(),
				Metric:    rule.metric,
				Value:     rule.value,
				Threshold: float64Ptr(rule.threshold),
				Timestamp: &domain.FlexTime{Time: s.now()},
			})
		case open != nil && *rule.value < rule.closeBelow:
			s.resolve(context.Background(), *open)
		}
	}
}

// nextRun counts the readings in a row that were over their line, and starts again at a reading that was not.
func (s *AlertingService) nextRun(key string, breached bool) int {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	if s.runs == nil {
		s.runs = map[string]int{}
	}
	if !breached {
		delete(s.runs, key)
		return 0
	}
	s.runs[key]++
	return s.runs[key]
}

// AlertChange is what one Track call raised or resolved, for notifying.
type AlertChange struct {
	Raised   *domain.Alert
	Resolved *domain.Alert
}

// Track keeps one open alert per project and metric while breached is true
// and resolves it once it is not; newAlert builds the alert to raise.
func (s *AlertingService) Track(projectID, metric string, breached bool, newAlert func() domain.Alert) AlertChange {
	return s.TrackAmong(s.GetActiveAlertsForProject(projectID), projectID, metric, breached, newAlert)
}

// OpenForProject reads a project's open alerts, giving up when ctx ends. A table that cannot be read is
// an error and not an empty list: a caller that read "none" would raise a second alert for each one open.
func (s *AlertingService) OpenForProject(ctx context.Context, projectID string) ([]domain.Alert, error) {
	if s.store != nil {
		return s.store.GetActiveAlertsForProject(ctx, projectID)
	}
	return s.GetActiveAlertsForProject(projectID), nil
}

// TrackAmong is Track against the project's open alerts as the caller has already read them, so a caller
// that tracks several metrics of one project reads the table once.
func (s *AlertingService) TrackAmong(active []domain.Alert, projectID, metric string, breached bool, newAlert func() domain.Alert) AlertChange {
	return s.TrackAmongWithin(context.Background(), active, projectID, metric, breached, newAlert)
}

// TrackAmongWithin is TrackAmong with a save that gives up when ctx ends. The alert is then not kept, so
// it is only for one that is raised again if its cause goes on.
func (s *AlertingService) TrackAmongWithin(ctx context.Context, active []domain.Alert, projectID, metric string, breached bool, newAlert func() domain.Alert) AlertChange {
	open := findAlert(active, metric)
	switch {
	case breached && open == nil:
		alert := newAlert()
		alert.ProjectID, alert.Metric = projectID, metric
		if alert.Timestamp == nil {
			alert.Timestamp = &domain.FlexTime{Time: s.now()}
		}
		s.addAlert(ctx, alert)
		return AlertChange{Raised: &alert}
	case !breached && open != nil:
		resolved := *open
		s.resolve(ctx, resolved)
		resolved.Resolved = true
		return AlertChange{Resolved: &resolved}
	}
	return AlertChange{}
}

// OpenPlatformMetrics is the set of metrics of the raised platform alerts (those
// with no project), read once. A failed read of the table is an error, not an
// empty set: GetActiveAlerts logs and answers empty, which a caller deciding
// what to drop must not mistake for "nothing is open".
func (s *AlertingService) OpenPlatformMetrics(ctx context.Context) (map[string]bool, error) {
	open := map[string]bool{}
	if s.store != nil {
		alerts, err := s.store.GetActiveAlerts(ctx)
		if err != nil {
			return nil, fmt.Errorf("read active alerts: %w", err)
		}
		for _, alert := range alerts {
			if alert.ProjectID == "" && !alert.Resolved {
				open[alert.Metric] = true
			}
		}
		return open, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, alert := range s.active {
		if alert.ProjectID == "" && !alert.Resolved {
			open[alert.Metric] = true
		}
	}
	return open, nil
}

// OpenAlertKeys is the alertKey of every raised alert, a project's ones too. A failed read of the table is
// an error, not an empty set.
func (s *AlertingService) OpenAlertKeys(ctx context.Context) (map[string]bool, error) {
	alerts, err := s.readOpenAlerts(ctx)
	if err != nil {
		return nil, err
	}
	open := map[string]bool{}
	for _, alert := range alerts {
		if !alert.Resolved {
			open[alertKey(alert)] = true
		}
	}
	return open, nil
}

func findAlert(alerts []domain.Alert, metric string) *domain.Alert {
	for i := range alerts {
		if alerts[i].Metric == metric {
			return &alerts[i]
		}
	}
	return nil
}

func (s *AlertingService) resolve(ctx context.Context, alert domain.Alert) {
	alert.Resolved = true
	closedAt := &domain.FlexTime{Time: s.now()}
	alert.ResolvedAt = closedAt
	if s.store != nil {
		s.save(ctx, alert)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.active {
		if s.active[i].ID == alert.ID {
			s.active[i].Resolved = true
			s.active[i].ResolvedAt = closedAt
		}
	}
	for i := range s.history {
		if s.history[i].ID == alert.ID {
			s.history[i].Resolved = true
			s.history[i].ResolvedAt = closedAt
		}
	}
	s.saveHistory()
}

// ResolveOpenPlatform resolves the open platform alerts (those with no
// project) that match returns true for, and returns them.
func (s *AlertingService) ResolveOpenPlatform(match func(domain.Alert) bool) []domain.Alert {
	var resolved []domain.Alert
	for _, alert := range s.GetActiveAlerts() {
		if alert.ProjectID != "" || alert.Resolved || !match(alert) {
			continue
		}
		s.resolve(context.Background(), alert)
		alert.Resolved = true
		resolved = append(resolved, alert)
	}
	return resolved
}

func (s *AlertingService) save(ctx context.Context, alert domain.Alert) {
	if err := s.store.SaveAlert(ctx, &alert); err != nil {
		log.Printf("alerts: save %s: %v", alert.ID, err)
	}
}

// oldestFirst turns a table read (newest first) into the order the file kept.
func oldestFirst(alerts []domain.Alert, err error) []domain.Alert {
	if err != nil {
		log.Printf("alerts: read: %v", err)
		return []domain.Alert{}
	}
	for i, j := 0, len(alerts)-1; i < j; i, j = i+1, j-1 {
		alerts[i], alerts[j] = alerts[j], alerts[i]
	}
	return alerts
}

func (s *AlertingService) saveHistory() {
	dir := s.storagePath
	if err := os.MkdirAll(dir, 0755); err != nil {
		log.Printf("WARN: mkdir %s: %v", dir, err)
		return
	}
	data, err := json.MarshalIndent(s.history, "", "  ")
	if err != nil {
		log.Printf("WARN: marshal alert history: %v", err)
		return
	}
	if err := os.WriteFile(filepath.Join(dir, alertsHistoryFile), data, 0644); err != nil {
		log.Printf("WARN: write %s: %v", filepath.Join(dir, alertsHistoryFile), err)
	}
}

func (s *AlertingService) loadHistory() {
	data, err := os.ReadFile(filepath.Join(s.storagePath, alertsHistoryFile))
	if err != nil {
		return
	}
	json.Unmarshal(data, &s.history)
}

func float64Ptr(f float64) *float64 { return &f }
