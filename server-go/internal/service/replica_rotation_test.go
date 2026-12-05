package service

import (
	"context"
	"encoding/hex"
	"errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

const (
	rotReaderCurrent = "projects/rot-db/credentials/" + roleReader
	rotReplicaReader = "projects/rot-rep/credentials/" + roleReader
)

func seedReader(h *rotationHarness) {
	h.vault.data[rotReaderCurrent] = map[string]string{
		"host": "h.local", "port": "5432", "database": "app", "username": roleReader, "password": testutil.FixturePassword(roleReader),
	}
}

// replicaClusterWithPrimary is the replica's CNPG cluster as the operator reports it.
func replicaClusterWithPrimary(id, primary string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": id + postgresClusterSuffix, "namespace": "org1-" + id},
		"status":   map[string]any{"currentPrimary": primary},
	}}
}

// addReplicaOf adds a live replica of the rotated project with its own filed copy of the read-only login, as
// the builder files it.
func addReplicaOf(t *testing.T, h *rotationHarness, id, status string) string {
	t.Helper()
	replica := &domain.DatabaseInstance{ProjectID: id, OrgID: "org1", Namespace: "org1-" + id, DBType: domain.PostgreSQL,
		Tier: domain.Free, Status: status, Kind: domain.KindReadReplica, SourceProjectID: rotProject, Infra: domain.NewInfraNames(id)}
	if err := h.store.Create(replica); err != nil {
		t.Fatal(err)
	}
	// The real store lists replicas; the harness's failing wrapper does not.
	h.svc.store = h.store
	h.kube.CRDs["org1-"+id+"/"+id+postgresClusterSuffix] = replicaClusterWithPrimary(id, id+"-postgres-1")
	path := "projects/" + id + "/credentials/" + roleReader
	h.vault.data[path] = map[string]string{"host": id + ".svc", "port": "5432", "database": "app", "username": roleReader, "password": "stale-" + id}
	return path
}

// EXC-956 round 3: the read-only login rotates like any other, its sessions end, and the copy each replica
// files of it is replaced, since nothing on the replica side holds the password but that record.
func TestRotation_WithReplicasTheReadOnlyLoginRotatesItsSessionsEndAndEachReplicaIsRefiled(t *testing.T) {
	h := newRotationHarness(t)
	seedReader(h)
	h.clusterWithReplicas()
	h.readRoleOn()
	observer := &rotationObserver{}
	h.svc.AddCredentialObserver(observer)
	first := addReplicaOf(t, h, "rot-rep", "ACTIVE")
	second := addReplicaOf(t, h, "rot-rep2", "ACTIVE")
	readerBefore := h.vault.data[rotReaderCurrent]["password"]
	got, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if err != nil {
		t.Fatal(err)
	}
	now := h.vault.data[rotReaderCurrent]["password"]
	if now == readerBefore {
		t.Fatal("the read-only login was not rotated")
	}
	for _, path := range []string{first, second} {
		if h.vault.data[path]["password"] != now || h.vault.data[path]["host"] == "" {
			t.Errorf("%s holds %v", path, h.vault.data[path])
		}
	}
	if len(got.StaleReplicas) != 0 {
		t.Errorf("stale %v", got.StaleReplicas)
	}
	for _, project := range []string{"rot-rep", "rot-rep2"} {
		if told := countOf(observer.projects, project); told != 1 {
			t.Errorf("observers were told of %s %d times, want once", project, told)
		}
		if announced := announcedFor(h.events.events, project); announced != 1 {
			t.Errorf("the change of %s was announced %d times, want once", project, announced)
		}
	}
	ended := strings.Join(sessionScripts(h.kube), "\n")
	if !strings.Contains(ended, hex.EncodeToString([]byte(roleReader))) {
		t.Errorf("the reader's sessions were not ended: %q", ended)
	}
}

func TestRotation_WithoutReplicasTheReadOnlyLoginRotatesToo(t *testing.T) {
	h := newRotationHarness(t)
	seedReader(h)
	readerBefore := h.vault.data[rotReaderCurrent]["password"]
	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err != nil {
		t.Fatal(err)
	}
	if h.vault.data[rotReaderCurrent]["password"] == readerBefore {
		t.Error("the read-only login was never rotated")
	}
}

// A replica being deleted, or one that never came up, holds no live copy and never blocks a rotation.
func TestRotation_AFailedOrDeletingReplicaDoesNotBlockTheReader(t *testing.T) {
	h := newRotationHarness(t)
	seedReader(h)
	addReplicaOf(t, h, "rot-rep", "FAILED")
	delete(h.vault.data, rotReplicaReader)
	addReplicaOf(t, h, "rot-rep2", string(domain.StatusPendingDeletion))
	if got, err := h.svc.RotateCredentials(context.Background(), rotProject); err != nil || len(got.StaleReplicas) != 0 {
		t.Fatalf("%v %+v", err, got)
	}
}

// A copy that cannot be re-filed is told to the caller, never a plain success, and the next rotation re-files it.
type replicaRefusingVault struct {
	*fakeVault
	refuse string
}

func (v *replicaRefusingVault) Put(p string, d map[string]string) error {
	if p == v.refuse {
		return errors.New("vault unavailable")
	}
	return v.fakeVault.Put(p, d)
}

func TestRotation_AReplicaCopyThatCannotBeRefiledIsNamedAndRetriedNextTime(t *testing.T) {
	h := newRotationHarness(t)
	seedReader(h)
	path := addReplicaOf(t, h, "rot-rep", "ACTIVE")
	h.svc.SetVault(&replicaRefusingVault{fakeVault: h.vault, refuse: path})
	got, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if err != nil {
		t.Fatalf("the rotation itself happened and its answer must not be lost: %v", err)
	}
	if len(got.StaleReplicas) != 1 || got.StaleReplicas[0] != (domain.StaleReplica{ReplicaID: "rot-rep", Reason: domain.StaleReasonRefileFailed}) {
		t.Fatalf("stale %v", got.StaleReplicas)
	}
	h.svc.SetVault(h.vault)
	got, err = h.svc.RotateCredentials(context.Background(), rotProject)
	if err != nil || len(got.StaleReplicas) != 0 || h.vault.data[path]["password"] != h.vault.data[rotReaderCurrent]["password"] {
		t.Fatalf("the next rotation did not re-file: %v %+v", err, got)
	}
}

func TestRotation_ALiveReplicaWithNoFiledCopyIsReportedStale(t *testing.T) {
	h := newRotationHarness(t)
	seedReader(h)
	path := addReplicaOf(t, h, "rot-rep", "ACTIVE")
	delete(h.vault.data, path)
	got, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if err != nil || len(got.StaleReplicas) != 1 {
		t.Fatalf("%v %+v", err, got)
	}
}

// The builder files the read-only login when the copy is done, so a rotation that landed during the copy is not lost.
func TestKubernetesReplicaBuild_FilesTheReadOnlyPasswordTheSourceHoldsWhenTheCopyEnds(t *testing.T) {
	svc, kube, vault := builtReplicaSetup(t)
	_ = kube
	replica := createReplica(t, svc)
	vault.data[vaultCredentialPath(replicaSrcID, roleReader)]["password"] = "rotated-during-copy"
	source, _ := svc.store.FindByProjectID(replicaSrcID)
	builder := svc.replicaBuilder.(*kubeReplicaBuilder)
	if err := builder.activate(context.Background(), replica, source); err != nil {
		t.Fatal(err)
	}
	if got := vault.data[vaultCredentialPath(replica.ProjectID, roleReader)]["password"]; got != "rotated-during-copy" {
		t.Errorf("the replica was filed %q", got)
	}
}

// A rotation that did not change the read-only login has nothing to re-file, so it reports nothing stale.
func TestRotation_ThatLeavesTheReadOnlyLoginAloneRefilesNothing(t *testing.T) {
	h := newRotationHarness(t)
	path := addReplicaOf(t, h, "rot-rep", "ACTIVE")
	delete(h.vault.data, path)
	got, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if err != nil || len(got.StaleReplicas) != 0 {
		t.Fatalf("%v %+v", err, got)
	}
}

func countOf(list []string, want string) int {
	n := 0
	for _, item := range list {
		if item == want {
			n++
		}
	}
	return n
}

func announcedFor(events []domain.PolicyChangeEvent, project string) int {
	n := 0
	for _, event := range events {
		if event.ProjectID == project && event.Kind == domain.CredentialChangeKind && event.Resource == roleReader {
			n++
		}
	}
	return n
}

// A replica's reader sessions end on the replica itself, once it has replayed past the rotation.
func TestRotation_EndsTheReadersSessionsOnTheReplicaAfterItReplayedTheRotation(t *testing.T) {
	h := newRotationHarness(t)
	seedReader(h)
	h.clusterWithReplicas()
	h.readRoleOn()
	addReplicaOf(t, h, "rot-rep", "ACTIVE")
	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err != nil {
		t.Fatal(err)
	}
	replicaPod := "org1-rot-rep/rot-rep-postgres-1"
	if countOf(h.kube.Calls, "ExecInPod:"+replicaPod) != 1 {
		t.Fatalf("calls %v", h.kube.Calls)
	}
	readerOnly := false
	for _, script := range sessionScripts(h.kube) {
		waits := strings.Contains(script, "pg_last_wal_replay_lsn() >= '"+rotPrimaryLSN+"'")
		if waits && strings.Contains(script, hex.EncodeToString([]byte(roleReader))) && !strings.Contains(script, hex.EncodeToString([]byte(roleApp))) {
			readerOnly = true
		}
	}
	if !readerOnly {
		t.Fatalf("no reader-only script waits for replay on the replica: %q", sessionScripts(h.kube))
	}
}

func TestRotation_WithTheFeatureOffTheReplicasSessionsAreLeft(t *testing.T) {
	h := newRotationHarness(t)
	seedReader(h)
	h.clusterWithReplicas()
	addReplicaOf(t, h, "rot-rep", "ACTIVE")
	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err != nil {
		t.Fatal(err)
	}
	if countOf(h.kube.Calls, "ExecInPod:org1-rot-rep/"+domain.NewInfraNames("rot-rep").PostgresPrimaryPod()) != 0 {
		t.Errorf("the replica was reached with the feature off: %v", h.kube.Calls)
	}
}

func TestRotation_AReplicaThatDoesNotReplayInTimeIsStaleWithAReasonCode(t *testing.T) {
	h := newRotationHarness(t)
	seedReader(h)
	h.clusterWithReplicas()
	h.readRoleOn()
	addReplicaOf(t, h, "rot-rep", "ACTIVE")
	replicaPod := domain.NewInfraNames("rot-rep").PostgresPrimaryPod()
	answer := h.kube.ExecAnswerInPod
	h.kube.ExecAnswerInPod = func(pod string, cmd []string) (string, error) {
		if pod == replicaPod {
			return "", errors.New("the replica has not replayed the password change")
		}
		return answer(pod, cmd)
	}
	got, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if err != nil || len(got.StaleReplicas) != 1 || got.StaleReplicas[0] != (domain.StaleReplica{ReplicaID: "rot-rep", Reason: domain.StaleReasonReplayLate}) {
		t.Fatalf("%v %+v", err, got)
	}
}

func TestRefileReplicaReaders_SaysWhyEachBranchFails(t *testing.T) {
	h := newRotationHarness(t)
	addReplicaOf(t, h, "rot-rep", "ACTIVE")
	source, _ := h.store.FindByProjectID(rotProject)
	rotated := []string{roleReader}
	// The rotated login cannot be read: every live replica is named, with that reason.
	got := h.svc.refileReplicaReaders(context.Background(), source, rotated)
	if got.Unchecked || len(got.Stale) != 1 || got.Stale[0].Reason != domain.StaleReasonReadFailed {
		t.Fatalf("%+v", got)
	}
	// The replicas cannot be listed: nothing is known, so no list and the flag.
	h.svc.store = flakyReplicaStore{InstanceStore: h.store, listErr: errors.New("store down")}
	got = h.svc.refileReplicaReaders(context.Background(), source, rotated)
	if !got.Unchecked || len(got.Stale) != 0 {
		t.Fatalf("%+v", got)
	}
}

// A source whose write position cannot be read cannot be waited for: the replica is stale, with the replay reason.
func TestRotation_ASourcePositionThatCannotBeReadLeavesTheReplicaStale(t *testing.T) {
	h := newRotationHarness(t)
	seedReader(h)
	h.clusterWithReplicas()
	h.readRoleOn()
	addReplicaOf(t, h, "rot-rep", "ACTIVE")
	answer, reads := h.kube.ExecAnswerInPod, 0
	h.kube.ExecAnswerInPod = func(pod string, cmd []string) (string, error) {
		if pod == rotPrimary && strings.Join(cmd, " ") == strings.Join(sessionPsql, " ") {
			if reads++; reads == 1 {
				return "not a position\n", nil
			}
		}
		return answer(pod, cmd)
	}
	got, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if err != nil || len(got.StaleReplicas) != 1 || got.StaleReplicas[0].Reason != domain.StaleReasonReplayLate {
		t.Fatalf("%v %+v", err, got)
	}
}

// A replica still copying has filed nothing and holds no sessions: it is left to the builder, which files the
// password the source holds when the copy ends. It is not stale and nothing is announced for it.
func TestRotation_AReplicaStillCopyingIsLeftAloneAndNotReportedStale(t *testing.T) {
	h := newRotationHarness(t)
	seedReader(h)
	h.clusterWithReplicas()
	h.readRoleOn()
	path := addReplicaOf(t, h, "rot-rep", "PROVISIONING")
	delete(h.vault.data, path)
	got, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if err != nil || len(got.StaleReplicas) != 0 {
		t.Fatalf("%v %+v", err, got)
	}
	if announcedFor(h.events.events, "rot-rep") != 0 {
		t.Error("a replica that holds no login was announced")
	}
	if countOf(h.kube.Calls, "ExecInPod:org1-rot-rep/rot-rep-postgres-1") != 0 {
		t.Errorf("a replica that is still copying was reached: %v", h.kube.Calls)
	}
}

// The replica's primary is whichever pod the operator says, not the first ordinal.
func TestRotation_EndsTheSessionsOnTheReplicasCurrentPrimary(t *testing.T) {
	h := newRotationHarness(t)
	seedReader(h)
	h.clusterWithReplicas()
	h.readRoleOn()
	addReplicaOf(t, h, "rot-rep", "ACTIVE")
	h.kube.CRDs["org1-rot-rep/rot-rep"+postgresClusterSuffix] = replicaClusterWithPrimary("rot-rep", "rot-rep-postgres-2")
	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err != nil {
		t.Fatal(err)
	}
	if countOf(h.kube.Calls, "ExecInPod:org1-rot-rep/rot-rep-postgres-2") != 1 || countOf(h.kube.Calls, "ExecInPod:org1-rot-rep/rot-rep-postgres-1") != 0 {
		t.Fatalf("calls %v", h.kube.Calls)
	}
}

func TestRotation_AReplicaClusterThatReportsNoPrimaryIsStaleWithTheReplayReason(t *testing.T) {
	h := newRotationHarness(t)
	seedReader(h)
	h.clusterWithReplicas()
	h.readRoleOn()
	addReplicaOf(t, h, "rot-rep", "ACTIVE")
	for name, change := range map[string]func(){
		"no cluster": func() { delete(h.kube.CRDs, "org1-rot-rep/rot-rep"+postgresClusterSuffix) },
		"no primary": func() {
			h.kube.CRDs["org1-rot-rep/rot-rep"+postgresClusterSuffix] = replicaClusterWithPrimary("rot-rep", "")
		},
	} {
		change()
		got, err := h.svc.RotateCredentials(context.Background(), rotProject)
		if err != nil || len(got.StaleReplicas) != 1 || got.StaleReplicas[0].Reason != domain.StaleReasonReplayLate {
			t.Fatalf("%s: %v %+v", name, err, got)
		}
	}
}

// A record that exists but cannot be read is not "nothing filed": the replica is named, even while it copies.
type replicaUnreadableVault struct {
	*fakeVault
	path string
}

func (v *replicaUnreadableVault) Get(p string) (map[string]string, error) {
	if p == v.path {
		return nil, errors.New("vault unavailable")
	}
	return v.fakeVault.Get(p)
}

func TestRotation_AFiledLoginThatCannotBeReadIsNamedEvenWhileTheReplicaCopies(t *testing.T) {
	h := newRotationHarness(t)
	seedReader(h)
	path := addReplicaOf(t, h, "rot-rep", "PROVISIONING")
	h.svc.SetVault(&replicaUnreadableVault{fakeVault: h.vault, path: path})
	got, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if err != nil || len(got.StaleReplicas) != 1 || got.StaleReplicas[0] != (domain.StaleReplica{ReplicaID: "rot-rep", Reason: domain.StaleReasonReadFailed}) {
		t.Fatalf("%v %+v", err, got)
	}
}
