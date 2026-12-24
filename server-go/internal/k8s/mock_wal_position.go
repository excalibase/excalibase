package k8s

import (
	"context"
	"regexp"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/pgroles"
)

// mockClock is the primary's clock a script that asks for it is answered with, unless the test gave one.
const mockClock = "2026-12-20T10:00:00.000000Z"

var (
	mockPositionLine = regexp.MustCompile(`^[0-9A-F]{1,8}/[0-9A-F]{1,8}$`)
	mockClockLine    = regexp.MustCompile(`^\d{4}-\d\d-\d\dT[\d:.]+Z$`)
)

// withWALPosition: a primary asked how far it has written answers with a position, and one asked for its clock with
// the clock, whatever else it was told to say. A position or a clock the test already answered with is kept.
func withWALPosition(err error, stdin, out string) string {
	if err != nil || !strings.Contains(stdin, "pg_current_wal_lsn") {
		return out
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if out == "" {
		lines = nil
	}
	position := "0/16B3748"
	if n := len(lines); n > 0 && mockPositionLine.MatchString(strings.TrimSpace(lines[n-1])) {
		position, lines = strings.TrimSpace(lines[n-1]), lines[:n-1]
	}
	if strings.Contains(stdin, "clock_timestamp") && !(len(lines) > 0 && mockClockLine.MatchString(strings.TrimSpace(lines[len(lines)-1]))) {
		lines = append(lines, mockClock)
	}
	return strings.Join(append(lines, position), "\n") + "\n"
}

// withEndMarkers: a role script that ran prints its end marker, and a primary asked for its position answers with
// one, whatever else they were told to say.
func withEndMarkers(err error, stdin, out string) string {
	out = withWALPosition(err, stdin, out)
	if err == nil && strings.Contains(stdin, pgroles.RoleSQLDoneMarker) {
		if out != "" && !strings.HasSuffix(out, "\n") {
			out += "\n"
		}
		out += pgroles.RoleSQLDoneMarker + "\n"
	}
	return out
}

func (m *MockClient) ExecInPod(ctx context.Context, namespace, pod, container string, cmd []string) (string, error) {
	out, err := m.exec(namespace, pod, cmd, "")
	// A script handed to the shell as an argument prints its end marker too.
	return withEndMarkers(err, strings.Join(cmd, " "), out), err
}
