package service

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// defaultSizeProbeInterval is how long a MySQL size answer is reused: the
// figure moves slowly and each read is an exec into a data pod.
const defaultSizeProbeInterval = 5 * time.Minute

// mysqlSchemaName is what a project's database name must look like to be put
// in a statement; anything else is not probed.
var mysqlSchemaName = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}$`)

// MySQLSizeStatement is the statement that prints a schema's size in bytes as
// information_schema counts it, for every place that asks a mysqld; false for a
// name that may not be put in a statement.
func MySQLSizeStatement(schema string) (string, bool) {
	if !mysqlSchemaName.MatchString(schema) {
		return "", false
	}
	return "SELECT CAST(COALESCE(SUM(data_length + index_length), 0) AS UNSIGNED) FROM information_schema.tables WHERE table_schema = '" + schema + "';\n", true
}

// ParseMySQLSize reads the one number the size statement prints.
func ParseMySQLSize(out string) (int64, error) {
	size, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if err != nil || size < 0 {
		return 0, fmt.Errorf("unexpected size answer %q", strings.TrimSpace(out))
	}
	return size, nil
}

// sizeProbe is one project's last size answer. mu is held for the length of a
// probe; the fields have their own lock so a read never waits on one.
type sizeProbe struct {
	mu     sync.Mutex
	fields sync.Mutex
	at     time.Time
	bytes  int64
	seen   bool
}

func (p *sizeProbe) read() (int64, time.Time, bool) {
	p.fields.Lock()
	defer p.fields.Unlock()
	return p.bytes, p.at, p.seen
}

func (p *sizeProbe) store(bytes int64, at time.Time) {
	p.fields.Lock()
	defer p.fields.Unlock()
	p.bytes, p.at, p.seen = bytes, at, true
}

// last is the stale figure, if there ever was one.
func (p *sizeProbe) last() (int64, bool) {
	bytes, _, seen := p.read()
	return bytes, seen
}

// SetSizeProbeInterval sets how often a MySQL project's size is read again.
func (s *MetricsService) SetSizeProbeInterval(every time.Duration) {
	s.sizeMu.Lock()
	defer s.sizeMu.Unlock()
	s.sizeEvery = every
}

// collectMySQLSize records the project's data size, reusing the last answer
// until the interval has passed. A probe that fails leaves the size unset.
func (s *MetricsService) collectMySQLSize(ctx context.Context, inst *domain.DatabaseInstance, metrics *domain.DatabaseMetrics) {
	if _, ok := MySQLSizeStatement(inst.DatabaseName); !ok {
		return
	}
	size, ok := s.cachedMySQLSize(ctx, inst)
	if !ok {
		return
	}
	gb := size / bytesPerGiB
	metrics.DatabaseSizeBytes, metrics.DatabaseSizeGB = &size, &gb
}

// mysqlSizeTimeout bounds one exec into a data pod, so a hung pod costs its
// own project one probe and no one else anything.
const mysqlSizeTimeout = 10 * time.Second

// cachedMySQLSize answers the project's last size while it is fresh. A probe
// holds only its own project's entry: another project's read, or a read of the
// same project while its probe is out, is answered from the last figure.
func (s *MetricsService) cachedMySQLSize(ctx context.Context, inst *domain.DatabaseInstance) (int64, bool) {
	entry := s.sizeEntry(inst.ProjectID)
	if !entry.mu.TryLock() {
		return entry.last()
	}
	defer entry.mu.Unlock()
	now := s.sizeNow()
	if bytes, at, seen := entry.read(); seen && now.Sub(at) < s.sizeInterval() {
		return bytes, true
	}
	probeCtx, cancel := context.WithTimeout(ctx, mysqlSizeTimeout)
	defer cancel()
	size, err := s.sizeProber()(probeCtx, inst)
	if err != nil {
		log.Printf("metrics of %s: mysql size: %v", inst.ProjectID, err)
		return entry.last()
	}
	entry.store(size, now)
	return size, true
}

// sizeEntry is the project's cache slot, made on first use.
func (s *MetricsService) sizeEntry(projectID string) *sizeProbe {
	s.sizeMu.Lock()
	defer s.sizeMu.Unlock()
	if s.sizes == nil {
		s.sizes = map[string]*sizeProbe{}
	}
	entry, ok := s.sizes[projectID]
	if !ok {
		entry = &sizeProbe{}
		s.sizes[projectID] = entry
	}
	return entry
}

// sizeProber is the probe, replaceable by a test that needs one to hang.
func (s *MetricsService) sizeProber() func(context.Context, *domain.DatabaseInstance) (int64, error) {
	if s.sizeProbeFn != nil {
		return s.sizeProbeFn
	}
	return s.probeMySQLSize
}

func (s *MetricsService) sizeNow() time.Time {
	if s.sizeClock != nil {
		return s.sizeClock()
	}
	return time.Now()
}

func (s *MetricsService) sizeInterval() time.Duration {
	if s.sizeEvery > 0 {
		return s.sizeEvery
	}
	return defaultSizeProbeInterval
}

// probeMySQLSize asks the first data pod that answers; replicas hold the same data.
func (s *MetricsService) probeMySQLSize(ctx context.Context, inst *domain.DatabaseInstance) (int64, error) {
	command := []string{"mysql", "--defaults-extra-file=" + provisioner.MOCOAdminDefaultsFile, "--batch", "--skip-column-names"}
	statement, ok := MySQLSizeStatement(inst.DatabaseName)
	if !ok {
		return 0, fmt.Errorf("database name %q is not probed", inst.DatabaseName)
	}
	var last error
	for _, pod := range s.volumePods(ctx, inst, mysqlVolume(inst)) {
		out, err := s.k8sClient.ExecInPodStdin(ctx, inst.Namespace, pod, provisioner.MOCOMySQLContainer, command, statement)
		if err != nil {
			last = fmt.Errorf("%s: %w", pod, err)
			continue
		}
		return ParseMySQLSize(out)
	}
	if last == nil {
		last = fmt.Errorf("no data pod to ask")
	}
	return 0, last
}
