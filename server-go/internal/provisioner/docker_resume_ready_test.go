package provisioner

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/testutil/proxyexec"
)

// startingDocker answers pg_isready as a server still starting does, for the first few probes.
type startingDocker struct {
	*mockDockerClient
	notReady int
	probes   int
}

func (s *startingDocker) ExecInContainer(ctx context.Context, id string, cmd []string) (int, error) {
	proxyexec.Check(cmd)
	if len(cmd) > 0 && cmd[0] == "pg_isready" {
		s.probes++
		if s.probes <= s.notReady {
			return 2, nil
		}
	}
	return s.mockDockerClient.ExecInContainer(ctx, id, cmd)
}

func fastStartPoller(timeout time.Duration) Poller {
	return Poller{Interval: time.Millisecond, Timeout: timeout, Now: time.Now, After: func(time.Duration) <-chan time.Time {
		c := make(chan time.Time, 1)
		c <- time.Now()
		return c
	}}
}

// A container the daemon reports running is not yet a database that answers: a held backup dumps it right after.
func TestDockerResumeReturnsOnlyOncePostgresAnswers(t *testing.T) {
	docker := &startingDocker{mockDockerClient: newMockDocker(), notReady: 3}
	docker.containers["c1"] = "stopped"
	p := NewDockerPostgreSQLProvisioner(docker)
	p.SetStartPoller(fastStartPoller(10 * time.Second))
	if err := p.Resume(context.Background(), "c1", "proj"); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if docker.probes != 4 {
		t.Fatalf("it probes until the server answers (3 refusals, then 1 answer): %d probes", docker.probes)
	}
}

func TestDockerResumeFailsWhenPostgresNeverAnswers(t *testing.T) {
	docker := &startingDocker{mockDockerClient: newMockDocker(), notReady: 1 << 30}
	docker.containers["c1"] = "stopped"
	p := NewDockerPostgreSQLProvisioner(docker)
	p.SetStartPoller(fastStartPoller(50 * time.Millisecond))
	err := p.Resume(context.Background(), "c1", "proj")
	if err == nil || !errors.Is(err, ErrWaitTimeout) || !strings.Contains(err.Error(), "accept connections") {
		t.Fatalf("a database that never answers fails the resume: %v", err)
	}
}
