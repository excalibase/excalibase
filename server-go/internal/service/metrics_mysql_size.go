package service

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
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

type sizeProbe struct {
	at    time.Time
	bytes int64
}

// SetSizeProbeInterval sets how often a MySQL project's size is read again.
func (s *MetricsService) SetSizeProbeInterval(every time.Duration) {
	s.sizeMu.Lock()
	defer s.sizeMu.Unlock()
	s.sizeEvery = every
}

// mysqlSizeStatement counts the tables and indexes of one schema as
// information_schema reports them, the figure MySQL exposes for size.
func mysqlSizeStatement(schema string) string {
	return "SELECT COALESCE(SUM(data_length + index_length), 0) FROM information_schema.tables WHERE table_schema = '" + schema + "';\n"
}

// parseMySQLSize reads the one number the size statement prints.
func parseMySQLSize(out string) (int64, error) {
	text := strings.TrimSpace(out)
	if size, err := strconv.ParseInt(text, 10, 64); err == nil && size >= 0 {
		return size, nil
	}
	whole, _, _ := strings.Cut(text, ".")
	size, err := strconv.ParseInt(whole, 10, 64)
	if err != nil || size < 0 {
		return 0, fmt.Errorf("unexpected size answer %q", text)
	}
	return size, nil
}

// collectMySQLSize records the project's data size, reusing the last answer
// until the interval has passed. A probe that fails leaves the size unset.
func (s *MetricsService) collectMySQLSize(ctx context.Context, inst *domain.DatabaseInstance, metrics *domain.DatabaseMetrics) {
	if !mysqlSchemaName.MatchString(inst.DatabaseName) {
		return
	}
	size, ok := s.cachedMySQLSize(ctx, inst)
	if !ok {
		return
	}
	gb := size / bytesPerGiB
	metrics.DatabaseSizeBytes, metrics.DatabaseSizeGB = &size, &gb
}

func (s *MetricsService) cachedMySQLSize(ctx context.Context, inst *domain.DatabaseInstance) (int64, bool) {
	s.sizeMu.Lock()
	defer s.sizeMu.Unlock()
	now := s.sizeNow()
	if last, seen := s.sizes[inst.ProjectID]; seen && now.Sub(last.at) < s.sizeInterval() {
		return last.bytes, true
	}
	size, err := s.probeMySQLSize(ctx, inst)
	if err != nil {
		log.Printf("metrics of %s: mysql size: %v", inst.ProjectID, err)
		return 0, false
	}
	if s.sizes == nil {
		s.sizes = map[string]sizeProbe{}
	}
	s.sizes[inst.ProjectID] = sizeProbe{at: now, bytes: size}
	return size, true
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
	statement := mysqlSizeStatement(inst.DatabaseName)
	var last error
	for _, pod := range s.volumePods(ctx, inst, mysqlVolume(inst)) {
		out, err := s.k8sClient.ExecInPodStdin(ctx, inst.Namespace, pod, provisioner.MOCOMySQLContainer, command, statement)
		if err != nil {
			last = fmt.Errorf("%s: %w", pod, err)
			continue
		}
		return parseMySQLSize(out)
	}
	if last == nil {
		last = fmt.Errorf("no data pod to ask")
	}
	return 0, last
}
