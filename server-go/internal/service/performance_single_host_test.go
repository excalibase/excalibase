package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/proxyexec"
)

// execInContainer answers a single host's psql: the answer by a word of the command, and what it was asked.
type execInContainer struct {
	answers  [][2]string
	commands []string
	targets  []string
	err      error
}

func (e *execInContainer) ExecInContainerStdin(_ context.Context, container string, cmd []string, stdin string) (string, error) {
	proxyexec.Check(cmd)
	joined := strings.Join(cmd, " ") + " " + stdin
	e.commands = append(e.commands, joined)
	e.targets = append(e.targets, container)
	if e.err != nil {
		return "", e.err
	}
	for _, pair := range e.answers {
		if strings.Contains(joined, pair[0]) {
			return pair[1], nil
		}
	}
	return "", nil
}

func singleHostPerf(t *testing.T) *PerformanceService {
	t.Helper()
	return noClusterPerf(t, domain.ModeDocker)
}

// noClusterPerf is a service with no Kubernetes client, for a project of the mode.
func noClusterPerf(t *testing.T, mode domain.DeploymentMode) *PerformanceService {
	t.Helper()
	store, _ := storage.NewFileSystemStore(t.TempDir())
	if err := store.Create(&domain.DatabaseInstance{ProjectID: testPerfDB, Namespace: "ctr-1", Status: "ACTIVE", DBType: domain.PostgreSQL,
		DeploymentMode: mode, DatabaseName: "perfdb"}); err != nil {
		t.Fatal(err)
	}
	// No Kubernetes client at all, as on a single host.
	return NewPerformanceService(store, nil)
}

func TestEveryPerformanceReadOfASingleHostWithoutADatabaseRuntimeIsAnErrorNotAPanic(t *testing.T) {
	svc := singleHostPerf(t)
	ctx := context.Background()
	reads := map[string]func() error{
		"summary":     func() error { _, err := svc.GetSummary(ctx, testPerfDB); return err },
		"top-queries": func() error { _, err := svc.GetTopQueries(ctx, testPerfDB, 10); return err },
		"wait-events": func() error { _, err := svc.GetWaitEvents(ctx, testPerfDB); return err },
	}
	for name, read := range reads {
		if err := read(); !errors.Is(err, ErrPerformanceUnavailable) {
			t.Errorf("%s: want ErrPerformanceUnavailable, got %v", name, err)
		}
	}
}

// A project row of a cluster install read where no cluster client exists must not panic either.
func TestAClusterProjectWithoutAClusterClientIsAnErrorNotAPanic(t *testing.T) {
	svc := noClusterPerf(t, domain.ModeK8s)
	ctx := context.Background()
	if _, err := svc.GetWaitEvents(ctx, testPerfDB); !errors.Is(err, ErrPerformanceUnavailable) {
		t.Errorf("wait events: %v", err)
	}
	if _, err := svc.GetTopQueries(ctx, testPerfDB, 10); !errors.Is(err, ErrPerformanceUnavailable) {
		t.Errorf("top queries: %v", err)
	}
}

func TestPerformanceReadsOfASingleHostAskItsContainer(t *testing.T) {
	svc := singleHostPerf(t)
	docker := &execInContainer{answers: [][2]string{
		{"SHOW server_version_num", "170000"},
		{projectStatementRoleFilter, `{"queries":[{"query":"SELECT $1","calls":3,"totalTimeMs":9,"meanTimeMs":3,"rows":3}],"slowCount":1,"avgMeanMs":3}`},
		{"pg_extension", "1"},
		{"wait_event_type", "IO|DataFileRead|2\n"},
	}}
	svc.WithDocker(docker)
	ctx := context.Background()

	events, err := svc.GetWaitEvents(ctx, testPerfDB)
	if err != nil || len(events) != 1 || events[0].WaitEvent != "DataFileRead" || events[0].Count != 2 {
		t.Fatalf("wait events: %v %v", events, err)
	}
	queries, err := svc.GetTopQueries(ctx, testPerfDB, 10)
	if err != nil || len(queries) != 1 || queries[0].Calls != 3 {
		t.Fatalf("top queries: %v %v", queries, err)
	}
	summary, err := svc.GetSummary(ctx, testPerfDB)
	if err != nil || !summary.Available || summary.SlowQueryCount == nil || *summary.SlowQueryCount != 1 {
		t.Fatalf("summary: %+v %v", summary, err)
	}
	for _, target := range docker.targets {
		if target != "ctr-1" {
			t.Fatalf("every statement runs in the project's container: %v", docker.targets)
		}
	}
}

func TestAContainerThatCannotBeAskedIsAnErrorOnASingleHost(t *testing.T) {
	svc := singleHostPerf(t)
	svc.WithDocker(&execInContainer{err: errors.New("container is not running")})
	if _, err := svc.GetWaitEvents(context.Background(), testPerfDB); err == nil || errors.Is(err, ErrPerformanceUnavailable) {
		t.Fatalf("a real failure is reported as itself: %v", err)
	}
}
