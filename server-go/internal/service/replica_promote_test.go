package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// promotable is a running replica of a source that files the logins a primary has, with a database that answers
// that it has left recovery as soon as the cluster is switched.
type promotable struct {
	svc     *ProvisioningService
	kube    *k8s.MockClient
	vault   *fakeVault
	source  *domain.DatabaseInstance
	replica *domain.DatabaseInstance
}

func newPromotable(t *testing.T) *promotable {
	t.Helper()
	replicaPromotePoll, replicaPromoteWait, replicaRestartGrace = time.Millisecond, 50*time.Millisecond, time.Millisecond
	svc, kube, vault := builtReplicaSetup(t)
	// A background run still writes the store after the status reads done: the test's files outlive it.
	t.Cleanup(svc.promotions.runs.Wait)
	svc.SetCredentialVerifier(&fakeRoleVerifier{})
	kube.StrictClusterUpdates = true
	kube.WildcardSecret = nil
	for _, role := range []string{roleAuthAdmin, roleApp, roleReader, roleAdmin} {
		vault.data[vaultCredentialPath(replicaSrcID, role)] = map[string]string{
			"host": "src-rw", "port": "5432", "database": "shop", "username": role, "password": "source-" + role}
	}
	kube.ExecAnswer = func(cmd []string) (string, error) {
		if strings.Contains(strings.Join(cmd, " "), "pg_is_in_recovery") {
			return "f\n", nil
		}
		return "", nil
	}
	replica := createReplica(t, svc)
	source, _ := svc.store.FindByProjectID(replicaSrcID)
	kube.Calls = nil
	return &promotable{svc: svc, kube: kube, vault: vault, source: source, replica: replica}
}

func (p *promotable) promote(t *testing.T) (*domain.DatabaseInstance, error) {
	t.Helper()
	return p.svc.PromoteReadReplica(context.Background(), replicaSrcID, p.replica.ProjectID)
}

func (p *promotable) call(prefix string) int {
	n := 0
	for _, call := range p.kube.Calls {
		if strings.HasPrefix(call, prefix) {
			n++
		}
	}
	return n
}

func (p *promotable) callAt(prefix string) int {
	return slices.IndexFunc(p.kube.Calls, func(call string) bool { return strings.HasPrefix(call, prefix) })
}

func TestPromoteReplica_BecomesAStandalonePrimaryOnItsOwnCluster(t *testing.T) {
	p := newPromotable(t)
	promoted, err := p.promote(t)
	if err != nil {
		t.Fatal(err)
	}
	if promoted.IsReadReplica() || promoted.SourceProjectID != "" || promoted.Username != "owner1" || promoted.Status != string(domain.StatusActive) {
		t.Fatalf("row %+v", promoted)
	}
	cluster := p.kube.CRDs[p.replica.Namespace+"/"+p.replica.Infra.PostgresCluster()]
	if on, found, _ := unstructured.NestedBool(cluster.Object, "spec", "replica", "enabled"); !found || on {
		t.Errorf("the replica cluster was not switched off: %v", cluster.Object["spec"])
	}
	if held, _ := p.svc.replicasOf(replicaSrcID); len(held) != 0 {
		t.Errorf("the source still lists %d replicas", len(held))
	}
}

func TestPromoteReplica_DetachesItFromTheSourceAfterItAcceptsWrites(t *testing.T) {
	p := newPromotable(t)
	if _, err := p.promote(t); err != nil {
		t.Fatal(err)
	}
	if _, still := p.kube.ReplicaAccess[p.source.Namespace+"/"+p.replica.ProjectID]; still {
		t.Error("the source still holds the replica's streaming login, line and policy")
	}
	applied, probed, removed := p.callAt("ApplyCRD:"), p.callAt("ExecInPod:"), p.callAt("RemoveReplicaStreamingAccess:")
	if applied < 0 || probed < applied || removed < probed {
		t.Errorf("order: switch %d, check writes %d, detach %d: the source is detached only once the database accepts writes (%v)", applied, probed, removed, p.kube.Calls)
	}
}

func TestPromoteReplica_GivesItLoginsOfItsOwnAndNoneOfTheSources(t *testing.T) {
	p := newPromotable(t)
	if _, err := p.promote(t); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{roleAuthAdmin, roleApp, roleReader, roleAdmin} {
		own := p.vault.data[vaultCredentialPath(p.replica.ProjectID, role)]
		theirs := p.vault.data[vaultCredentialPath(replicaSrcID, role)]
		if own["password"] == "" || own["password"] == theirs["password"] {
			t.Errorf("%s: the promoted database holds %q, the source's is %q", role, own["password"], theirs["password"])
		}
		if own["host"] == theirs["host"] {
			t.Errorf("%s: the record points at the source's host %q", role, own["host"])
		}
	}
	if owner := p.vault.data[vaultCredentialPath(p.replica.ProjectID, roleAdmin)]; owner["username"] != "owner1" {
		t.Errorf("the owner record names %q", owner["username"])
	}
	for _, path := range p.vault.pendingPaths(p.replica.ProjectID) {
		t.Errorf("a pending credential was left at %s", path)
	}
}

func (f *fakeVault) pendingPaths(projectID string) []string {
	var left []string
	for path := range f.data {
		if strings.HasPrefix(path, vaultCredentialPrefix(projectID)) && strings.Contains(path, "pending") {
			left = append(left, path)
		}
	}
	return left
}

func TestPromoteReplica_ClosesTheReplicationLoginsItCarriedFromTheSource(t *testing.T) {
	p := newPromotable(t)
	if _, err := p.promote(t); err != nil {
		t.Fatal(err)
	}
	closed := false
	for _, sql := range p.kube.ExecStdin {
		if strings.Contains(sql, "NOLOGIN") && strings.Contains(sql, "NOREPLICATION") && strings.Contains(sql, "rolreplication") {
			closed = true
		}
	}
	if !closed {
		t.Errorf("no statement closed the replica_ logins: %v", p.kube.ExecStdin)
	}
}

func TestPromoteReplica_RefusesWhatIsNotAReadyReplicaAndChangesNothing(t *testing.T) {
	cases := map[string]struct {
		prepare func(p *promotable)
		want    error
	}{
		"a replica still being built": {func(p *promotable) {
			p.setStatus(t, string(domain.StatusProvisioning))
		}, ErrProjectNotActive},
		"a failed replica": {func(p *promotable) { p.setStatus(t, "FAILED") }, ErrProjectNotActive},
		"a replica whose pod is not ready": {func(p *promotable) {
			p.kube.WildcardPodReady = false
			p.kube.PodReady = map[string]bool{p.replica.Namespace + "/" + p.replica.Infra.PostgresPrimaryPod(): false}
		}, ErrReplicaNotReady},
		"a replica promoted already": {func(p *promotable) {
			if err := p.svc.store.(storage.ReplicaPromoter).PromoteReplica(p.replica.ProjectID, storage.Promotion{OwnerUsername: "owner1"}, 0); err != nil {
				t.Fatal(err)
			}
		}, storage.ErrNotAReplica},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			p := newPromotable(t)
			c.prepare(p)
			p.kube.Calls = nil
			if _, err := p.promote(t); !errors.Is(err, c.want) {
				t.Fatalf("err %v, want %v", err, c.want)
			}
			if p.call("ApplyCRD:") != 0 || p.call("RemoveReplicaStreamingAccess:") != 0 {
				t.Errorf("a refused promotion touched the cluster: %v", p.kube.Calls)
			}
		})
	}
}

func (p *promotable) setStatus(t *testing.T, status string) {
	t.Helper()
	stored, _ := p.svc.store.FindByProjectID(p.replica.ProjectID)
	stored.Status = status
	if err := p.svc.store.Update(stored); err != nil {
		t.Fatal(err)
	}
}

func TestPromoteReplica_ADatabaseThatIsNotThisSourcesReplicaIsNotFound(t *testing.T) {
	p := newPromotable(t)
	other := *p.source
	other.ProjectID, other.Infra, other.Namespace = "proj-other01", domain.NewInfraNames("proj-other01"), "org1-proj-other01"
	foreign := other
	foreign.ProjectID, foreign.OrgID, foreign.Infra = "proj-foreign1", "org2", domain.NewInfraNames("proj-foreign1")
	for _, inst := range []*domain.DatabaseInstance{&other, &foreign} {
		if err := p.svc.store.Create(inst); err != nil {
			t.Fatal(err)
		}
	}
	for name, id := range map[string]string{"no such project": "proj-ghost001", "another org's project": foreign.ProjectID, "the source itself": replicaSrcID} {
		if _, err := p.svc.PromoteReadReplica(context.Background(), replicaSrcID, id); !errors.Is(err, ErrProjectNotFound) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := p.svc.PromoteReadReplica(context.Background(), other.ProjectID, p.replica.ProjectID); !errors.Is(err, ErrProjectNotFound) {
		t.Errorf("a replica of another source: %v", err)
	}
	if p.call("ApplyCRD:") != 0 {
		t.Error("the cluster was touched")
	}
}

func TestPromoteReplica_RefusesWhileAnotherOperationHoldsTheReplica(t *testing.T) {
	p := newPromotable(t)
	release, _, err := p.svc.claimer().Claim(context.Background(), p.replica.ProjectID, OperationDeletion)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := p.promote(t); !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("err %v", err)
	}
	if p.call("ApplyCRD:") != 0 {
		t.Error("the cluster was touched while the lease was held elsewhere")
	}
}

func TestPromoteReplica_ANeededProjectSlotThatIsGoneRefusesItBeforeTheClusterChanges(t *testing.T) {
	p := newPromotable(t)
	p.svc.projectCap = func(context.Context, domain.TierType) (int, bool) { return 1, true }
	_, err := p.promote(t)
	var limit *OrgProjectLimitError
	if !errors.As(err, &limit) {
		t.Fatalf("err %v", err)
	}
	if p.call("ApplyCRD:") != 0 {
		t.Error("a promotion the plan would refuse changed the cluster first")
	}
	if stored, _ := p.svc.store.FindByProjectID(p.replica.ProjectID); !stored.IsReadReplica() {
		t.Error("the row changed")
	}
}

func TestPromoteReplica_AStepThatFailsAfterTheSwitchCanBeFinishedByAskingAgain(t *testing.T) {
	p := newPromotable(t)
	p.kube.ReplicaAccessErr = errors.New("source unreachable")
	_, err := p.promote(t)
	if !errors.Is(err, ErrPromotionUnfinished) {
		t.Fatalf("err %v", err)
	}
	if stored, _ := p.svc.store.FindByProjectID(p.replica.ProjectID); !stored.IsReadReplica() {
		t.Fatal("the row flipped before the database was detached")
	}
	p.kube.ReplicaAccessErr = nil
	promoted, err := p.promote(t)
	if err != nil {
		t.Fatalf("the second attempt: %v", err)
	}
	if promoted.IsReadReplica() {
		t.Error("the second attempt did not finish")
	}
}

func TestPromoteReplica_AWaitThatNeverSeesWritesLeavesTheRowAReplica(t *testing.T) {
	p := newPromotable(t)
	p.kube.ExecAnswer = func([]string) (string, error) { return "t\n", nil }
	if _, err := p.promote(t); !errors.Is(err, ErrPromotionUnfinished) {
		t.Fatalf("err %v", err)
	}
	if p.call("RemoveReplicaStreamingAccess:") != 0 {
		t.Error("the source was detached while the database still replayed")
	}
	if stored, _ := p.svc.store.FindByProjectID(p.replica.ProjectID); !stored.IsReadReplica() {
		t.Error("the row flipped")
	}
}

func TestPromoteReplica_NeedsAPlatformThatCanDoIt(t *testing.T) {
	p := newPromotable(t)
	p.svc.credVerifier = nil
	if _, err := p.promote(t); !errors.Is(err, ErrReplicaPromoteUnavailable) {
		t.Fatalf("err %v", err)
	}
}

func TestPromoteReplica_ASuspendedOrgCannotPromote(t *testing.T) {
	p := newPromotable(t)
	p.svc.SetOrgGuard(suspendedGuardOver(t, p.source, "org1"))
	if _, err := p.promote(t); !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Fatalf("err %v", err)
	}
	if p.call("ApplyCRD:") != 0 {
		t.Error("a suspended org's cluster was changed")
	}
}

// A caller that hangs up does not stop a promotion half way: the steps after the switch run to the end.
func TestPromoteReplica_ACallerThatHangsUpDoesNotStopItHalfWay(t *testing.T) {
	p := newPromotable(t)
	ctx, cancel := context.WithCancel(context.Background())
	asked := 0
	p.kube.ExecAnswer = func(cmd []string) (string, error) {
		if !strings.Contains(strings.Join(cmd, " "), "pg_is_in_recovery") {
			return "", nil
		}
		asked++
		if asked == 1 {
			cancel()
			return "t\n", nil
		}
		return "f\n", nil
	}
	if _, err := p.svc.PromoteReadReplica(ctx, replicaSrcID, p.replica.ProjectID); err != nil {
		t.Fatalf("err %v", err)
	}
	if stored, _ := p.svc.store.FindByProjectID(p.replica.ProjectID); stored.IsReadReplica() {
		t.Error("the promotion stopped half way")
	}
}
