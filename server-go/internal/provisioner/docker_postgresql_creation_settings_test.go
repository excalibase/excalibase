package provisioner

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil/proxyexec"
)

func provisionedWith(t *testing.T, plan config.TierConfig, documentDB bool) *mockDockerClient {
	t.Helper()
	docker := newMockDocker()
	req := domain.ProvisioningRequest{ProjectName: "shop", DBType: domain.PostgreSQL, PostgresVersion: "17", DocumentDB: documentDB}
	if _, err := NewDockerPostgreSQLProvisioner(docker).Provision(context.Background(), req, plan, func(domain.ProvisioningStage) {}); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	return docker
}

func alteredBy(docker *mockDockerClient) string {
	var all []string
	for _, cmd := range docker.execLog {
		if joined := strings.Join(cmd, " "); strings.Contains(joined, "ALTER SYSTEM") {
			all = append(all, joined)
		}
	}
	return strings.Join(all, "\n")
}

// Bug 56: max_connections is read at start, so a single-host container made on
// the smallest plan gets 60, and the memory guard's settings, before it is
// handed out: not at a later pass, up to ten minutes on.
func TestDockerNewSmallPlanContainerStartsWith60ConnectionsAndTheMemoryGuard(t *testing.T) {
	docker := provisionedWith(t, config.TierConfig{Memory: "512Mi", CPU: "0.5", MaxConnections: 60}, false)
	altered := alteredBy(docker)
	for _, want := range []string{"max_connections = '60'", "jit = 'off'", "max_parallel_workers_per_gather = '0'", "hash_mem_multiplier = '1'", "work_mem = '2MB'"} {
		if !strings.Contains(altered, want) {
			t.Errorf("no ALTER SYSTEM SET %s in:\n%s", want, altered)
		}
	}
	if docker.stops == 0 {
		t.Error("the container was not restarted, so max_connections would not take")
	}
}

func TestDockerNewSmallPlanDocumentDBContainerStartsWith60Connections(t *testing.T) {
	docker := provisionedWith(t, config.TierConfig{Memory: "512Mi", CPU: "0.5", MaxConnections: 60}, true)
	if altered := alteredBy(docker); !strings.Contains(altered, "max_connections = '60'") {
		t.Errorf("DocumentDB container not given 60:\n%s", altered)
	}
}

// Control: a plan of 2Gi that keeps Postgres's 100 sets nothing and restarts nothing.
func TestDockerALargePlanContainerIsLeftOnPostgresDefaults(t *testing.T) {
	docker := provisionedWith(t, config.TierConfig{Memory: "4Gi", CPU: "2", MaxConnections: 100}, false)
	if altered := alteredBy(docker); altered != "" {
		t.Errorf("a 4Gi container was altered:\n%s", altered)
	}
	if docker.stops != 0 {
		t.Errorf("a 4Gi container was restarted %d times", docker.stops)
	}
}

// Rule 3 on a single host: the pass over existing containers never writes max_connections.
func TestDockerMemoryGuardPassNeverTouchesMaxConnections(t *testing.T) {
	docker := &guardExec{mockDockerClient: &mockDockerClient{}, answers: []string{guardReadSmall}}
	if _, err := NewDockerPostgreSQLProvisioner(docker).SetMemoryGuard(context.Background(), "c1", config.TierConfig{Memory: "512Mi", MaxConnections: 60}); err != nil {
		t.Fatal(err)
	}
	for _, sent := range docker.sent {
		if strings.Contains(sent, "max_connections") {
			t.Errorf("the pass wrote max_connections:\n%s", sent)
		}
	}
}

func TestDockerMemoryGuardPassReadsSettingsAsPostgresShowsThem(t *testing.T) {
	if !strings.Contains(guardSettingsSQL, "current_setting") {
		t.Error("work_mem is read as pg_settings.setting (2048, in kB), which never equals 2MB")
	}
}

// A container whose plan settings cannot be written or applied is not handed out.
func TestDockerNewSmallPlanContainerIsRefusedWhenItsSettingsFail(t *testing.T) {
	small := config.TierConfig{Memory: "512Mi", CPU: "0.5", MaxConnections: 60}
	req := domain.ProvisioningRequest{ProjectName: "shop", DBType: domain.PostgreSQL, PostgresVersion: "17"}
	for name, tc := range map[string]struct {
		set  func(*mockDockerClient)
		want string
	}{
		"the write is refused": {func(m *mockDockerClient) { m.execCode = 1 }, "plan's settings"},
		"the stop fails":       {func(m *mockDockerClient) { m.failOn = "stop" }, "max_connections"},
	} {
		t.Run(name, func(t *testing.T) {
			docker := newMockDocker()
			tc.set(docker)
			_, err := NewDockerPostgreSQLProvisioner(docker).Provision(context.Background(), req, small, func(domain.ProvisioningStage) {})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to name %q", err, tc.want)
			}
		})
	}
}

func TestSetCreationSettings_ReportsAFailedStartAndAFailedExec(t *testing.T) {
	small := config.TierConfig{Memory: "512Mi", MaxConnections: 60}
	docker := newMockDocker()
	docker.containers["c1"] = "running"
	docker.failOn = "start"
	if err := NewDockerPostgreSQLProvisioner(docker).setCreationSettings(context.Background(), "c1", "app", small, 0); err == nil || !strings.Contains(err.Error(), "start with the plan") {
		t.Errorf("a failed start: %v", err)
	}
	execFails := &execFailing{mockDockerClient: newMockDocker()}
	if err := NewDockerPostgreSQLProvisioner(execFails).setCreationSettings(context.Background(), "c1", "app", small, 0); err == nil || !strings.Contains(err.Error(), "plan's settings") {
		t.Errorf("a failed exec: %v", err)
	}
}

type execFailing struct{ *mockDockerClient }

func (e *execFailing) ExecInContainer(_ context.Context, _ string, cmd []string) (int, error) {
	proxyexec.Check(cmd)
	return 0, errors.New("exec refused")
}
