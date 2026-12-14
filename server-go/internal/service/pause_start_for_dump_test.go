package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// stoppableWorkload is a pauser whose workload is stopped or running, and which counts the starts it was asked for.
type stoppableWorkload struct {
	fakePauser
	stopped    bool
	stoppedErr error
	namespaces []string
}

func (s *stoppableWorkload) WorkloadStopped(context.Context, string, string) (bool, error) {
	return s.stopped, s.stoppedErr
}

func (s *stoppableWorkload) Resume(ctx context.Context, namespace, projectID string) error {
	s.namespaces = append(s.namespaces, namespace)
	return s.fakePauser.Resume(ctx, namespace, projectID)
}

func pauseServiceOf(pausers map[domain.DeploymentMode]provisioner.Pauser, engines map[domain.DatabaseType]provisioner.Pauser) *PauseService {
	return NewPauseService(PauseServiceConfig{Pausers: pausers, EnginePausers: engines})
}

func TestAStoppedDatabaseIsStartedForItsDump(t *testing.T) {
	for _, mode := range []domain.DeploymentMode{domain.ModeDocker, domain.ModeK8s} {
		pauser := &stoppableWorkload{stopped: true}
		svc := pauseServiceOf(map[domain.DeploymentMode]provisioner.Pauser{mode: pauser}, nil)
		inst := heldTestInstance(mode)
		if err := svc.StartForBackup(context.Background(), inst); err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		if len(pauser.namespaces) != 1 || pauser.namespaces[0] != inst.Namespace {
			t.Fatalf("%s: the stopped database is started once, by its namespace: %v", mode, pauser.namespaces)
		}
	}
}

// The control of the test above: a database that runs is left as it is, so the start is the stopped state's.
func TestARunningDatabaseIsNotStartedForItsDump(t *testing.T) {
	pauser := &stoppableWorkload{stopped: false}
	svc := pauseServiceOf(map[domain.DeploymentMode]provisioner.Pauser{domain.ModeDocker: pauser}, nil)
	if err := svc.StartForBackup(context.Background(), heldTestInstance(domain.ModeDocker)); err != nil {
		t.Fatal(err)
	}
	if len(pauser.namespaces) != 0 {
		t.Fatalf("nothing is started: %v", pauser.namespaces)
	}
}

func TestAStateThatCannotBeReadIsNotTakenForStoppedOrRunning(t *testing.T) {
	pauser := &stoppableWorkload{stoppedErr: errors.New("the daemon does not answer")}
	svc := pauseServiceOf(map[domain.DeploymentMode]provisioner.Pauser{domain.ModeDocker: pauser}, nil)
	if err := svc.StartForBackup(context.Background(), heldTestInstance(domain.ModeDocker)); err == nil {
		t.Fatal("an unreadable state is an error, not a pass")
	}
	if len(pauser.namespaces) != 0 {
		t.Fatalf("nothing is started on a guess: %v", pauser.namespaces)
	}
}

func TestAStartThatFailsIsReported(t *testing.T) {
	pauser := &stoppableWorkload{stopped: true}
	pauser.resumeErr = errors.New("no room on the server")
	svc := pauseServiceOf(map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: pauser}, nil)
	if err := svc.StartForBackup(context.Background(), heldTestInstance(domain.ModeK8s)); err == nil {
		t.Fatal("a database that did not start cannot be dumped")
	}
}

func TestAMySQLDatabaseIsStartedByItsOwnEnginePauser(t *testing.T) {
	postgres := &stoppableWorkload{stopped: true}
	mysql := &stoppableWorkload{stopped: true}
	svc := pauseServiceOf(map[domain.DeploymentMode]provisioner.Pauser{domain.ModeDocker: postgres},
		map[domain.DatabaseType]provisioner.Pauser{domain.MySQL: mysql})
	inst := heldTestInstance(domain.ModeDocker)
	inst.DBType = domain.MySQL
	if err := svc.StartForBackup(context.Background(), inst); err != nil {
		t.Fatal(err)
	}
	if len(mysql.namespaces) != 1 || len(postgres.namespaces) != 0 {
		t.Fatalf("the engine's own pauser starts it: mysql %v postgres %v", mysql.namespaces, postgres.namespaces)
	}
}

func TestADatabaseNoPauserReachesIsLeftToItsDump(t *testing.T) {
	svc := pauseServiceOf(map[domain.DeploymentMode]provisioner.Pauser{}, nil)
	if err := svc.StartForBackup(context.Background(), heldTestInstance(domain.ModeDocker)); err != nil {
		t.Fatalf("no pauser, nothing to start: %v", err)
	}
}
