package metrics

import (
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// projectStates are the states a project can be stuck in. A restore that waits for its customer is not one
// that is running.
var projectStates = []string{"creating", "creating_replica", "restoring", "restore_interrupted", "deleting"}

var projectStateAgeDesc = prometheus.NewDesc(
	"excalibase_project_state_oldest_age_seconds",
	"Age of the project that has been longest in the state; 0 when there is none. Absent while the platform database cannot be read.",
	[]string{"state"}, nil,
)

// projectStateAgeCollector exports the last read of the ages, and nothing once that read is too old to mean
// anything.
type projectStateAgeCollector struct {
	now     func() time.Time
	mu      sync.Mutex
	ages    map[string]float64
	expires time.Time
}

func newProjectStateAges(now func() time.Time) *projectStateAgeCollector {
	return &projectStateAgeCollector{now: now}
}

var projectStateAges = newProjectStateAges(time.Now)

func init() { prometheus.MustRegister(projectStateAges) }

// SetProjectStateAges records a read of the ages, to be exported for life.
func SetProjectStateAges(ages map[string]float64, life time.Duration) {
	projectStateAges.set(ages, life)
}

func (c *projectStateAgeCollector) set(ages map[string]float64, life time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ages, c.expires = ages, c.now().Add(life)
}

// Describe implements prometheus.Collector.
func (c *projectStateAgeCollector) Describe(ch chan<- *prometheus.Desc) { ch <- projectStateAgeDesc }

// Collect implements prometheus.Collector.
func (c *projectStateAgeCollector) Collect(ch chan<- prometheus.Metric) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.expires.IsZero() || c.now().After(c.expires) {
		return
	}
	for _, state := range projectStates {
		ch <- prometheus.MustNewConstMetric(projectStateAgeDesc, prometheus.GaugeValue, c.ages[state], state)
	}
}
