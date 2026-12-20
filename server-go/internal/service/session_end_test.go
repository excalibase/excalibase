package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// EXC-675: a rotated password ends the sessions opened with the old one, on
// the primary and on each replica once it has replayed the change.

const (
	rotPrimaryLSN = "0/3000060"
	rotPrimary    = rotProject + "-postgres-1"
)

// clusterWithReplicas seeds the CNPG cluster: -1 is the primary, -2 and -3 replicas.
func (h *rotationHarness) clusterWithReplicas() {
	cluster := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": rotProject + postgresClusterSuffix, "namespace": rotNamespace},
		"status": map[string]any{
			"currentPrimary": rotPrimary,
			"instanceNames":  []any{rotPrimary, rotProject + "-postgres-2", rotProject + "-postgres-3"},
			"instancesStatus": map[string]any{
				"healthy": []any{rotPrimary, rotProject + "-postgres-2", rotProject + "-postgres-3"},
			},
		},
	}}
	h.kube.CRDs[rotNamespace+"/"+rotProject+postgresClusterSuffix] = cluster
	h.kube.ExecAnswerInPod = func(pod string, _ []string) (string, error) {
		if pod == rotPrimary {
			return "2\n" + lateCutoff + "\n" + rotPrimaryLSN + "\n", nil
		}
		return "1\n", nil
	}
}

func (h *rotationHarness) readRoleOn() {
	h.svc.SetFeatures(features.NewStatic())
}

// sessionScripts are the session-ending scripts each pod was given, in order.
func sessionScripts(kube *k8s.MockClient) []string {
	var scripts []string
	for _, stdin := range kube.ExecStdin {
		if strings.Contains(stdin, "pg_terminate_backend") {
			scripts = append(scripts, stdin)
		}
	}
	return scripts
}

// Sessions end only after every password has changed, so a copy that cannot
// end them never leaves a role, the owner included, on its old password.
func TestRotationChangesEveryPasswordBeforeEndingSessions(t *testing.T) {
	h := newRotationHarness(t)
	h.clusterWithReplicas()
	h.readRoleOn()
	h.kube.ExecAnswerInPod = func(pod string, _ []string) (string, error) {
		if pod == rotPrimary {
			return lateCutoff + "\n" + rotPrimaryLSN + "\n", nil
		}
		return "", errors.New("the replica has not replayed the password change")
	}

	answer, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if err != nil || !answer.OldSessionsOpen || answer.Password == "" {
		t.Fatalf("answer = %+v, err = %v, want the new password with the old sessions flagged open", answer, err)
	}
	for path, role := range map[string]string{rotAuthCurrent: roleAuthAdmin, rotAppCurrent: roleApp, rotAdminCurrent: rotOwner} {
		if h.vault.data[path]["password"] == testutil.FixturePassword(role) {
			t.Errorf("%s kept its old password", role)
		}
	}
	if order := rotatedRoleOrder(t, h.kube.ExecStdin); len(order) != 3 {
		t.Fatalf("ALTERs = %v, want all three roles", order)
	}
}

// A replica CNPG does not report healthy (pending, lagging, failed) is not
// waited on: the reset succeeds and says it is catching up (bug 58), and the healthy ones still end their sessions.
func TestRotationSkipsAndReportsAReplicaThatIsNotReady(t *testing.T) {
	h := newRotationHarness(t)
	h.clusterWithReplicas()
	h.readRoleOn()
	h.svc.store = &pendingEnds{InstanceStore: h.store}
	cluster := h.kube.CRDs[rotNamespace+"/"+rotProject+postgresClusterSuffix]
	_ = unstructured.SetNestedField(cluster.Object, map[string]any{
		"healthy": []any{rotPrimary, rotProject + "-postgres-2"},
		"failed":  []any{rotProject + "-postgres-3"},
	}, "status", "instancesStatus")

	answer, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if err != nil || answer.CopiesCatchingUp != 1 || answer.OldSessionsOpen {
		t.Fatalf("answer = %+v, err = %v, want a success naming one copy still catching up", answer, err)
	}
	if h.vault.data[rotAdminCurrent]["password"] == testutil.FixturePassword(rotOwner) {
		t.Error("the owner kept its old password")
	}
	podsAsked := strings.Join(h.kube.Calls, " ")
	if strings.Contains(podsAsked, rotNamespace+"/"+rotProject+"-postgres-3") {
		t.Error("the unready replica was waited on")
	}
	if !strings.Contains(podsAsked, rotNamespace+"/"+rotProject+"-postgres-2") {
		t.Error("the healthy replica was not reached")
	}
	if scripts := sessionScripts(h.kube); len(scripts) != 2 {
		t.Fatalf("session scripts = %d, want the primary and the healthy replica", len(scripts))
	}
}

// The password is already promoted when its sessions cannot all be ended;
// the caller still gets it, flagged, and a retry rotates again.
func TestRotationReportsSessionsAReplicaCouldNotEnd(t *testing.T) {
	h := newRotationHarness(t)
	h.clusterWithReplicas()
	h.readRoleOn()
	h.kube.ExecAnswerInPod = func(pod string, _ []string) (string, error) {
		switch pod {
		case rotPrimary:
			return lateCutoff + "\n" + rotPrimaryLSN + "\n", nil
		case rotProject + "-postgres-3":
			return "", errors.New("the replica has not replayed the password change")
		}
		return "", nil
	}

	answer, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if err != nil || answer == nil || !answer.OldSessionsOpen || answer.Password == "" {
		t.Fatalf("answer = %+v, err = %v, want the new password with the old sessions flagged open", answer, err)
	}
	if h.vault.data[rotAuthCurrent]["password"] == testutil.FixturePassword(roleAuthAdmin) {
		t.Error("the proved password was not kept as current")
	}
}

// A single host runs one container per database: the password changes there,
// and the old sessions end there, through the container engine.
func TestSingleHostPostgresRotationRunsInTheContainer(t *testing.T) {
	h := newRotationHarness(t)
	inst, _ := h.store.FindByProjectID(rotProject)
	inst.DeploymentMode = domain.ModeDocker
	if err := h.store.Update(inst); err != nil {
		t.Fatalf("update: %v", err)
	}
	docker := &fakeDockerClientForAdapter{}
	h.svc.SetDockerClient(docker)
	h.readRoleOn()

	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err != nil {
		t.Fatalf("RotateCredentials: %v", err)
	}
	if order := rotatedRoleOrder(t, docker.stdins); len(order) != 3 {
		t.Fatalf("container ALTERs = %v, want three", order)
	}
	ended := 0
	for _, stdin := range docker.stdins {
		if strings.Contains(stdin, "pg_terminate_backend") {
			ended++
		}
	}
	if ended != 1 {
		t.Fatalf("container session scripts = %d, want 1", ended)
	}
	if len(h.kube.ExecStdin) != 0 {
		t.Fatal("a single-host rotation reached the cluster client")
	}
}

func TestRotationReplacesTheReaderBeforeTheOwner(t *testing.T) {
	h := newRotationHarness(t)
	h.vault.data["projects/rot-db/credentials/"+roleReader] = map[string]string{
		"host": "h.local", "port": "5432", "database": "app",
		"username": roleReader, "password": testutil.FixturePassword(roleReader),
	}

	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err != nil {
		t.Fatalf("RotateCredentials: %v", err)
	}
	order := rotatedRoleOrder(t, h.kube.ExecStdin)
	want := []string{roleAuthAdmin, roleApp, roleReader, rotOwner}
	if strings.Join(order, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v, want %v", order, want)
	}
}

type rotationObserver struct{ projects []string }

func (r *rotationObserver) CredentialsRotated(projectID string) {
	r.projects = append(r.projects, projectID)
}

// The platform's own pools hold the old password; each promoted role tells them.
func TestRotationTellsCredentialObservers(t *testing.T) {
	h := newRotationHarness(t)
	observer := &rotationObserver{}
	h.svc.AddCredentialObserver(observer)
	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err != nil {
		t.Fatalf("RotateCredentials: %v", err)
	}
	if len(observer.projects) != 3 || observer.projects[0] != rotProject {
		t.Fatalf("observer told %v, want the project once per role", observer.projects)
	}
}

// A later role failing does not leave the roles already rotated with their
// old sessions open; both failures reach the caller.
func TestRotationEndsRotatedRolesSessionsWhenALaterRoleFails(t *testing.T) {
	h := newRotationHarness(t)
	h.clusterWithReplicas()
	h.readRoleOn()
	h.verifier.accept = func(username, _ string) error {
		if username == rotOwner {
			return errors.New("authentication failed")
		}
		return nil
	}
	h.kube.ExecAnswerInPod = func(pod string, _ []string) (string, error) {
		switch pod {
		case rotPrimary:
			return lateCutoff + "\n" + rotPrimaryLSN + "\n", nil
		case rotProject + "-postgres-3":
			return "", errors.New("the replica has not replayed the password change")
		}
		return "", nil
	}

	_, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if err == nil || !strings.Contains(err.Error(), "rotate admin credential") || !strings.Contains(err.Error(), rotProject+"-postgres-3") {
		t.Fatalf("err = %v, want the owner's failure and the unended sessions", err)
	}
	scripts := sessionScripts(h.kube)
	if len(scripts) != 3 {
		t.Fatalf("session scripts = %d, want one per copy", len(scripts))
	}
	for _, role := range []string{roleAuthAdmin, roleApp} {
		if !strings.Contains(scripts[0], sqlTextLiteral(role)) {
			t.Errorf("%s was rotated but its sessions were left open", role)
		}
	}
	if strings.Contains(scripts[0], sqlTextLiteral(rotOwner)) {
		t.Error("the owner's sessions were ended though its password did not change")
	}
}
