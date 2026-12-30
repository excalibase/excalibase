package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// EXC-1371: the helper step inside the platform. It must never hold up or harm
// anything else.

type alwaysLeads struct{}

func (alwaysLeads) IsLeader(context.Context) (bool, error) { return true, nil }

// A second project beside the harness's own.
const secondProject = "proj-second"

func addSecondProject(t *testing.T, h *mongoUsersHarness) {
	t.Helper()
	inst, err := h.store.FindByProjectID(mongoProject)
	if err != nil {
		t.Fatal(err)
	}
	inst.ProjectID, inst.Namespace = secondProject, "ns-second"
	inst.Infra = domain.NewInfraNames(secondProject)
	if err := h.store.Create(inst); err != nil {
		t.Fatal(err)
	}
	cluster := mongoCluster()
	cluster.SetName(secondProject + "-postgres")
	cluster.SetNamespace("ns-second")
	if err := h.kube.ApplyCRD(context.Background(), k8s.CNPGClusterGVR, "ns-second", cluster); err != nil {
		t.Fatal(err)
	}
}

// deadlines records the limit each namespace's first command was given.
type deadlines struct {
	*k8s.MockClient
	seen  map[string]time.Time
	order []string
}

func (d *deadlines) ExecInPodStdin(ctx context.Context, namespace, pod, container string, cmd []string, stdin string) (string, error) {
	if _, ok := d.seen[namespace]; !ok {
		limit, _ := ctx.Deadline()
		d.seen[namespace] = limit
		d.order = append(d.order, namespace)
		time.Sleep(20 * time.Millisecond)
	}
	return d.MockClient.ExecInPodStdin(ctx, namespace, pod, container, cmd, stdin)
}

func TestHelperPassGivesEveryProjectItsOwnTimeLimit(t *testing.T) {
	h := newMongoUsersHarness(t)
	addSecondProject(t, h)
	spy := &deadlines{MockClient: h.kube, seen: map[string]time.Time{}}
	h.svc.k8sClient = spy
	start := time.Now()

	h.svc.ReconcileHelperDatabases(context.Background())

	if len(spy.order) != 2 {
		t.Fatalf("reached %v", spy.order)
	}
	first, second := spy.seen[spy.order[0]], spy.seen[spy.order[1]]
	if first.IsZero() || first.After(start.Add(reconcileTimeout+time.Second)) || !second.After(first) {
		t.Errorf("limits %v then %v, from %v", first, second, start)
	}
}

func TestOneFailingProjectDoesNotStopTheHelperPass(t *testing.T) {
	for _, broken := range []string{mongoPrimary, "ns-second/" + mongoProject + "-postgres-2"} {
		h := newMongoUsersHarness(t)
		addSecondProject(t, h)
		h.kube.ExecError[broken] = errors.New("ERROR:  No space left on device")

		failed := h.svc.ReconcileHelperDatabases(context.Background())

		if len(failed) != 1 || helperScripts(h.kube.ExecStdin, "'ready'") != 2 {
			t.Errorf("%s: failed %v, sent %q", broken, failed, h.kube.ExecStdin)
		}
	}
}

// The pass is long: a project paused or deleted under it is no failure.
func TestHelperStepOnAProjectPausedOrDeletedMeanwhileIsNoFailure(t *testing.T) {
	for name, gone := range map[string]func(*mongoUsersHarness, *domain.DatabaseInstance) error{
		"paused": func(h *mongoUsersHarness, i *domain.DatabaseInstance) error {
			i.Status = string(domain.StatusPaused)
			return h.store.Update(i)
		},
		"deleted": func(h *mongoUsersHarness, i *domain.DatabaseInstance) error { return h.store.Delete(i.ProjectID) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newMongoUsersHarness(t)
			inst, err := h.store.FindByProjectID(mongoProject)
			if err != nil {
				t.Fatal(err)
			}
			h.kube.ExecAnswerStdin = func(string) (string, error) {
				if err := gone(h, inst); err != nil {
					t.Error(err)
				}
				return "", errors.New("container is not running")
			}
			if failed := h.svc.ReconcileHelperDatabases(context.Background()); len(failed) != 0 {
				t.Errorf("failed %v", failed)
			}
		})
	}
}

// writes are the statements that change something on a server.
func writes(sent []string) (n int) {
	for _, stdin := range sent {
		for _, verb := range []string{"CREATE ", "REVOKE ", "ALTER ", "DROP "} {
			if strings.Contains(stdin, verb) {
				n++
				break
			}
		}
	}
	return n
}

func TestAHelperThatIsReadyIsOnlyRead(t *testing.T) {
	h := newMongoUsersHarness(t)
	h.kube.ExecAnswerStdin = func(stdin string) (string, error) {
		switch {
		case strings.Contains(stdin, "'ready'"):
			return "ready\n", nil
		case strings.Contains(stdin, "pg_extension"):
			return "plpgsql\nvector\n", nil
		}
		return "", nil
	}
	if failed := h.svc.ReconcileHelperDatabases(context.Background()); len(failed) != 0 {
		t.Fatal(failed)
	}
	if len(h.kube.ExecStdin) == 0 || writes(h.kube.ExecStdin) != 0 {
		t.Errorf("wrote: %q", h.kube.ExecStdin)
	}
}

// The session the project's own pass uses: a customer's settings cannot stop
// it, and a customer's lock or a stuck statement ends by itself on the server.
func TestHelperPassUsesThePinnedSession(t *testing.T) {
	h := newMongoUsersHarness(t)

	h.svc.ReconcileHelperDatabases(context.Background())

	commands := 0
	for _, command := range h.kube.ExecCommands {
		if !strings.Contains(command, "-f -") {
			continue
		}
		commands++
		for _, option := range []string{"lock_timeout=3s", "role=none", "local_preload_libraries=", "default_transaction_read_only=off", "log_statement=none"} {
			if !strings.Contains(command, option) {
				t.Errorf("%q lacks %s", command, option)
			}
		}
	}
	if commands == 0 {
		t.Fatal("nothing was sent")
	}
	for _, stdin := range h.kube.ExecStdin {
		if !strings.Contains(stdin, "SET statement_timeout = '100s'") {
			t.Errorf("no server-side limit: %q", stdin)
		}
	}
}

func TestThePeriodicPassCallsTheHelperStep(t *testing.T) {
	h := newMongoUsersHarness(t)

	h.svc.RunRoleReconcile(context.Background(), alwaysLeads{})

	if helperScripts(h.kube.ExecStdin, createHelper) != 1 {
		t.Fatalf("sent %q", h.kube.ExecStdin)
	}
}

func TestCreatingAProjectCallsTheHelperStep(t *testing.T) {
	h := newRegistrationHarness(t)
	cluster := mongoCluster()
	cluster.SetName("proj-reg1-postgres")
	cluster.SetNamespace("org-reg-proj-reg1")
	if err := h.kube.ApplyCRD(context.Background(), k8s.CNPGClusterGVR, "org-reg-proj-reg1", cluster); err != nil {
		t.Fatal(err)
	}

	if err := h.svc.RegisterProject(context.Background(), restoredInstance(), RegistrationOptions{}); err != nil {
		t.Fatal(err)
	}
	if helperScripts(h.kube.ExecStdin, createHelper) != 1 {
		t.Fatalf("sent %q", h.kube.ExecStdin)
	}
}
