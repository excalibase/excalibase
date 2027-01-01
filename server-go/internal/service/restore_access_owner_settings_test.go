package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/dbscript"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1451: a database's owner can attach settings to it that stop the step which revokes the old API keys again.

// onPostgres17 is the answer to the version question of a 17.
const onPostgres17 = "170002\n"

// answerVersion answers the version question, and leaves every other command without stdin as it was.
func answerVersion(h *rotationHarness, version string, failed error) {
	h.kube.ExecAnswer = func(cmd []string) (string, error) {
		if isProbe(cmd) {
			return version, failed
		}
		return "", nil
	}
}

func keyBatches(h *rotationHarness) int {
	sent := 0
	for _, batch := range h.kube.ExecStdin {
		if strings.Contains(batch, "auth.api_keys") {
			sent++
		}
	}
	return sent
}

func TestTheRevokesRunOnceOnAConnectionTheOwnersSettingsDoNotReach(t *testing.T) {
	down := errors.New("down")
	for name, c := range map[string]struct {
		version        string
		unasked, batch error
		namesLimit     bool
	}{
		"16":                       {version: "160004\n"},
		"17":                       {version: onPostgres17, namesLimit: true},
		"18":                       {version: "180000\n", namesLimit: true},
		"17, the batch fails":      {version: onPostgres17, batch: down, namesLimit: true},
		"version not answered":     {unasked: down},
		"not answered, and fails":  {unasked: down, batch: down},
		"the answer is no version": {version: "?"},
	} {
		t.Run(name, func(t *testing.T) {
			source := oneRevoked()
			h, inst := accessHarness(t, source, "")
			answerVersion(h, c.version, c.unasked)
			h.kube.ExecAnswerStdin = func(string) (string, error) { return "revoked:3\n", c.batch }

			err := h.svc.reapplyKeyRevokes(context.Background(), inst)
			if !errors.Is(err, c.batch) || (err == nil) != (c.batch == nil) {
				t.Fatalf("got %v, want %v", err, c.batch)
			}
			if sent := keyBatches(h); sent != 1 {
				t.Errorf("the batch was sent %d times", sent)
			}
			if stamped := len(source.recorded); (stamped == 1) != (c.batch == nil) {
				t.Errorf("%d keys had their tokens refused", stamped)
			}
			assertOwnerKeptOut(t, h.kube.ExecCommands[len(h.kube.ExecCommands)-1], c.namesLimit)
		})
	}
}

// assertOwnerKeptOut: the connection names every setting an owner could stop the batch with, and waits for a lock.
func assertOwnerKeptOut(t *testing.T, command string, namesLimit bool) {
	t.Helper()
	for _, pinned := range []string{"dbname='app'", "-c statement_timeout=0", "-c role=none", "-c local_preload_libraries= ",
		"-c synchronous_commit=on"} {
		if !strings.Contains(command, pinned) {
			t.Errorf("the connection lacks %q: %s", pinned, command)
		}
	}
	// Of two values for one setting the server takes the last.
	if pins := strings.Split(command, "lock_timeout="); !strings.HasPrefix(pins[len(pins)-1], "5min") {
		t.Errorf("the lock limit is not the long one: %s", command)
	}
	if strings.Contains(command, "transaction_timeout=0") != namesLimit {
		t.Errorf("transaction_timeout on this version: %s", command)
	}
}

// namelessHost is a single host's container, which answers 17 to the version question and takes every script.
type namelessHost struct {
	provisioner.DockerClient
	scripts int
}

func (n *namelessHost) ExecInContainerStdin(_ context.Context, container string, cmd []string, stdin string) (string, error) {
	if container != "db-1" {
		return "", errors.New("another container")
	}
	if isProbe(cmd) {
		return onPostgres17, nil
	}
	n.scripts++
	return "revoked:3\n" + dbscript.Done + "\n", nil
}

// A single host has no pod, so a project there is not asked for the names one is built from.
func TestTheRevokesOnASingleHostAskForNoPod(t *testing.T) {
	source, host := oneRevoked(), &namelessHost{}
	svc := NewProvisioningService(nil, nil, nil)
	svc.SetDockerClient(host)
	svc.SetKeyRevocations(source)
	inst := &domain.DatabaseInstance{ProjectID: rotProject, DeploymentMode: domain.ModeDocker, Namespace: "db-1", DatabaseName: "app"}
	if err := svc.reapplyKeyRevokes(context.Background(), inst); err != nil {
		t.Fatal(err)
	}
	if err := svc.EndAppSignIns(context.Background(), inst); err != nil {
		t.Fatal(err)
	}
	if host.scripts != 2 || len(source.recorded) != 1 {
		t.Errorf("%d scripts sent, %d keys had their tokens refused", host.scripts, len(source.recorded))
	}
}

// realAccess is the fake project side with the service's own steps.
type realAccess struct {
	*inPlaceWorld
	svc  *ProvisioningService
	inst *domain.DatabaseInstance
}

func (a *realAccess) ReapplyAccess(ctx context.Context, _ *domain.DatabaseInstance) error {
	return a.svc.reapplyKeyRevokes(ctx, a.inst)
}

func (a *realAccess) EndAppSignIns(ctx context.Context, _ *domain.DatabaseInstance) error {
	return a.svc.EndAppSignIns(ctx, a.inst)
}

// Whatever stops the step, customers are let in only after it has run.
func TestNoCustomerIsLetInBeforeTheKeysAreRevokedAgain(t *testing.T) {
	down := errors.New("down")
	for name, c := range map[string]struct {
		// refused is how the database answers each batch in turn; after the last one it takes them.
		refused []error
		unasked error
		status  domain.ProvisioningStage
		admits  int
	}{
		"revokes refused, taken on the way back":  {[]error{down}, nil, domain.StatusActive, 1},
		"sign-ins refused, taken on the way back": {[]error{nil, down}, nil, domain.StatusActive, 1},
		"revokes refused both ways":               {[]error{down, down}, nil, domain.StatusRestoring, 0},
		"version not answered, refused both ways": {[]error{down, down}, down, domain.StatusRestoring, 0},
	} {
		t.Run(name, func(t *testing.T) {
			h, inst := accessHarness(t, oneRevoked(), "")
			answerVersion(h, onPostgres17, c.unasked)
			refused := slices.Clone(c.refused)
			h.kube.ExecAnswerStdin = func(string) (string, error) {
				if len(refused) == 0 {
					return "revoked:3\n", nil
				}
				err := refused[0]
				refused = refused[1:]
				return "", err
			}
			world, restorer := newInPlaceWorld(t, inPlaceProject())
			restorer.projects = &realAccess{inPlaceWorld: world, svc: h.svc, inst: inst}
			if err := restorer.Restore(context.Background(), &shutUntilAdmitted{inPlaceWorld: world}, "proj-a", restoreAt()); err == nil {
				t.Fatal("the restore reported success")
			}
			row, err := world.instances.FindByProjectID("proj-a")
			if err != nil {
				t.Fatal(err)
			}
			admits := strings.Count(strings.Join(world.calls, " "), "admit")
			if row.Status != string(c.status) || admits != c.admits {
				t.Errorf("status %s, let in %d times; want %s, %d", row.Status, admits, c.status, c.admits)
			}
		})
	}
}
