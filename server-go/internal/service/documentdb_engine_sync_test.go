package service

import (
	"context"
	"errors"
	"fmt"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/testutil/testca"
)

// EXC-930: a DocumentDB project that existed before the engine record is given
// one by a sync that can be run again and again, and by a backfill over every
// DocumentDB project.

func (h *mongoUsersHarness) sync() (DocumentRecordOutcome, error) {
	return h.svc.EnsureDocumentEngineRecord(context.Background(), mongoProject)
}

func (h *mongoUsersHarness) record() map[string]string {
	return h.vault.data[documentRecordVaultPath(mongoProject)]
}

// loginChangesSince is whether any statement after the first n made or dropped a role.
func (h *mongoUsersHarness) loginChangesSince(n int) bool {
	for _, statement := range h.kube.ExecStdin[n:] {
		if strings.Contains(statement, "CREATE ROLE") || strings.Contains(statement, "DROP ROLE") {
			return true
		}
	}
	return false
}

func TestASyncRefusesAProjectThatDeclaredNoCollectionsAndTouchesNothing(t *testing.T) {
	h := newMongoUsersHarness(t)
	if _, err := h.sync(); !errors.Is(err, ErrDocumentCollectionsMissing) {
		t.Fatalf("err = %v", err)
	}
	if len(h.kube.ExecStdin) != 0 || h.record() != nil {
		t.Errorf("a refused sync changed something: %d statements, record %v", len(h.kube.ExecStdin), h.record() != nil)
	}
}

func TestASyncRefusesAProjectWhoseGatewayCAIsMissing(t *testing.T) {
	h := newMongoUsersHarness(t)
	if err := h.declare(ordersCollection); err != nil {
		t.Fatal(err)
	}
	h.kube.NoClusterCA = true
	if _, err := h.sync(); !errors.Is(err, ErrDocumentCAMissing) {
		t.Fatalf("err = %v", err)
	}
	if len(h.kube.ExecStdin) != 0 || h.record() != nil {
		t.Error("a sync with no CA made a login or a record")
	}
}

func TestASyncCreatesTheRecordWithTheDeclaredCollectionsAndIsIdempotent(t *testing.T) {
	h := newMongoUsersHarness(t)
	if err := h.declare(ordersCollection); err != nil {
		t.Fatal(err)
	}
	outcome, err := h.sync()
	if err != nil || outcome != DocumentRecordCreated {
		t.Fatalf("outcome %q err %v", outcome, err)
	}
	record := h.record()
	if record["collections"] != ordersCollection || record["username"] != domain.DocumentEngineLogin || !domain.DocumentRecordServable(record) {
		t.Fatalf("record = %v", redactPassword(record))
	}
	password, statements := record["password"], len(h.kube.ExecStdin)
	for range 3 {
		outcome, err := h.sync()
		if err != nil || outcome != DocumentRecordUnchanged {
			t.Fatalf("a re-run: outcome %q err %v", outcome, err)
		}
	}
	if h.record()["password"] != password || h.loginChangesSince(statements) {
		t.Error("a re-run replaced the login")
	}
}

type staleCase struct {
	stale func(h *mongoUsersHarness)
	fixed func(record map[string]string) bool
}

func staleAddressCases(t *testing.T) map[string]staleCase {
	return map[string]staleCase{
		"the cluster's CA changed": {
			func(h *mongoUsersHarness) {
				h.kube.Secrets[mongoNamespace+"/"+mongoProject+"-postgres-ca"] = map[string][]byte{"ca.crt": []byte(testca.New(t, "rotated").PEM)}
			},
			func(record map[string]string) bool {
				return !strings.Contains(record["sslrootcert"], "mock-cluster-ca")
			},
		},
		"the host changed": {
			func(h *mongoUsersHarness) { h.record()["host"] = "old.example" },
			func(record map[string]string) bool { return record["host"] != "old.example" },
		},
		"the port changed": {
			func(h *mongoUsersHarness) { h.record()["port"] = "1" },
			func(record map[string]string) bool { return record["port"] == "10260" },
		},
		"the database changed": {
			func(h *mongoUsersHarness) { h.record()["database"] = "olddb" },
			func(record map[string]string) bool { return record["database"] != "olddb" },
		},
	}
}

func TestASyncRefreshesAStaleAddressAndKeepsTheLogin(t *testing.T) {
	for name, c := range staleAddressCases(t) {
		t.Run(name, func(t *testing.T) { checkStaleAddressRefreshed(t, c) })
	}
}

func checkStaleAddressRefreshed(t *testing.T, c staleCase) {
	t.Helper()
	h := newMongoUsersHarness(t)
	if err := h.declare(ordersCollection); err != nil {
		t.Fatal(err)
	}
	if _, err := h.sync(); err != nil {
		t.Fatal(err)
	}
	before, statements := h.record()["password"], len(h.kube.ExecStdin)
	c.stale(h)
	outcome, err := h.sync()
	if err != nil || outcome != DocumentRecordUpdated {
		t.Fatalf("outcome %q err %v", outcome, err)
	}
	if h.record()["password"] != before || h.loginChangesSince(statements) {
		t.Error("an address change replaced the login")
	}
	if !c.fixed(h.record()) {
		t.Errorf("not refreshed: %v", redactPassword(h.record()))
	}
}

func TestASyncReplacesARecordThatIsNotUsable(t *testing.T) {
	for name, broken := range map[string]func(h *mongoUsersHarness){
		"the login changed":    func(h *mongoUsersHarness) { h.record()["username"] = "someone" },
		"the password is gone": func(h *mongoUsersHarness) { delete(h.record(), "password") },
	} {
		t.Run(name, func(t *testing.T) {
			h := newMongoUsersHarness(t)
			if err := h.declare(ordersCollection); err != nil {
				t.Fatal(err)
			}
			if _, err := h.sync(); err != nil {
				t.Fatal(err)
			}
			before := h.record()["password"]
			broken(h)
			outcome, err := h.sync()
			if err != nil || outcome != DocumentRecordUpdated {
				t.Fatalf("outcome %q err %v", outcome, err)
			}
			if h.record()["password"] == before || !domain.DocumentRecordServable(h.record()) {
				t.Errorf("not rebuilt: %v", redactPassword(h.record()))
			}
		})
	}
}

func TestASyncSetsTheFiledPasswordOnALoginThatKeptAnOldOne(t *testing.T) {
	h := newMongoUsersHarness(t)
	if err := h.declare(ordersCollection); err != nil {
		t.Fatal(err)
	}
	if _, err := h.sync(); err != nil {
		t.Fatal(err)
	}
	statements := len(h.kube.ExecStdin)
	if _, err := h.sync(); err != nil {
		t.Fatal(err)
	}
	reset := false
	for _, statement := range h.kube.ExecStdin[statements:] {
		reset = reset || strings.Contains(statement, "ALTER ROLE")
	}
	if !reset {
		t.Error("the login was left with whatever password it had, not the filed one")
	}
}

func TestASyncPutsNewlyDeclaredCollectionsWithoutReplacingTheLogin(t *testing.T) {
	h := newMongoUsersHarness(t)
	if err := h.declare(ordersCollection); err != nil {
		t.Fatal(err)
	}
	if _, err := h.sync(); err != nil {
		t.Fatal(err)
	}
	password, statements := h.record()["password"], len(h.kube.ExecStdin)
	h.vault.data[documentCollectionsVaultPath(mongoProject)] = map[string]string{"collections": `[{"name":"users"}]`}
	outcome, err := h.sync()
	if err != nil || outcome != DocumentRecordUpdated {
		t.Fatalf("outcome %q err %v", outcome, err)
	}
	if h.record()["password"] != password || h.loginChangesSince(statements) || h.record()["collections"] != `[{"name":"users"}]` {
		t.Errorf("record = %v", redactPassword(h.record()))
	}
}

func TestASyncOnlyServesAnActiveDocumentDBProject(t *testing.T) {
	h := newMongoUsersHarness(t)
	if err := h.declare(ordersCollection); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.EnsureDocumentEngineRecord(context.Background(), "proj-unknown"); err == nil {
		t.Error("an unknown project was synced")
	}
	inst, _ := h.store.FindByProjectID(mongoProject)
	inst.Status = "PAUSED"
	if err := h.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	if _, err := h.sync(); err == nil {
		t.Error("a paused project was synced")
	}
	if len(h.kube.ExecStdin) != 0 {
		t.Error("statements ran against a project that was refused")
	}
}

func TestASyncPutsNoSecretInItsErrors(t *testing.T) {
	h := newMongoUsersHarness(t)
	if err := h.declare(ordersCollection); err != nil {
		t.Fatal(err)
	}
	h.vault.failPath = documentRecordVaultPath(mongoProject)
	_, err := h.sync()
	if err == nil {
		t.Fatal("an unfiled record was reported as synced")
	}
	last := h.kube.ExecStdin[len(h.kube.ExecStdin)-1]
	if !strings.Contains(last, "DROP ROLE") || strings.Contains(last, "CREATE ROLE") {
		t.Errorf("the unfiled login was not taken back: %s", last)
	}
}

func (h *mongoUsersHarness) addProject(t *testing.T, id, status string, documentDB bool) {
	t.Helper()
	inst := documentDBProject()
	inst.ProjectID, inst.Namespace, inst.Status, inst.DocumentDB = id, "org-doc-"+id, status, documentDB
	if err := h.store.Create(inst); err != nil {
		t.Fatal(err)
	}
}

func backfillByProject(t *testing.T, h *mongoUsersHarness) (map[string]DocumentBackfillResult, []DocumentBackfillResult) {
	t.Helper()
	results, err := h.svc.BackfillDocumentEngineRecords(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	byProject := map[string]DocumentBackfillResult{}
	for _, result := range results {
		byProject[result.ProjectID] = result
	}
	return byProject, results
}

func TestBackfillSyncsEveryDocumentDBProjectAndNoOther(t *testing.T) {
	h := newMongoUsersHarness(t)
	if err := h.declare(ordersCollection); err != nil {
		t.Fatal(err)
	}
	h.addProject(t, "proj-nodecl001", "ACTIVE", true)
	h.addProject(t, "proj-plain0001", "ACTIVE", false)
	h.addProject(t, "proj-paused001", "PAUSED", true)
	byProject, results := backfillByProject(t, h)
	if len(byProject) != 3 || byProject["proj-plain0001"].ProjectID != "" {
		t.Fatalf("results = %+v", results)
	}
	if byProject[mongoProject].Outcome != DocumentRecordCreated {
		t.Errorf("declared project: %+v", byProject[mongoProject])
	}
	if got := byProject["proj-nodecl001"]; got.Outcome != DocumentRecordRefused || !strings.Contains(got.Reason, ErrDocumentCollectionsMissing.Error()) {
		t.Errorf("project with no collections: %+v", got)
	}
	if got := byProject["proj-paused001"]; got.Outcome != DocumentRecordSkipped {
		t.Errorf("paused project: %+v", got)
	}
	for _, id := range []string{"proj-plain0001", "proj-nodecl001", "proj-paused001"} {
		if _, has := h.vault.data[documentRecordVaultPath(id)]; has {
			t.Errorf("a record was filed for %s", id)
		}
	}
	if strings.Contains(fmt.Sprintf("%+v", results), h.record()["password"]) {
		t.Error("a result carries the password")
	}
	again, _ := backfillByProject(t, h)
	if again[mongoProject].Outcome != DocumentRecordUnchanged {
		t.Errorf("a re-run: %+v", again[mongoProject])
	}
}

func (h *mongoUsersHarness) withEngine() *mongoUsersHarness {
	h.svc.SetFeatures(features.NewStatic(features.DocumentDBEngine))
	h.svc.SetDocumentPermissions(fakePermissionDocs{})
	return h
}

func TestDeclaringCollectionsMakesTheRecordAtOnceWhileTheFeatureIsOn(t *testing.T) {
	h := newMongoUsersHarness(t).withEngine()
	if err := h.declare(ordersCollection); err != nil {
		t.Fatal(err)
	}
	if !domain.DocumentRecordServable(h.record()) || h.record()["collections"] != ordersCollection {
		t.Fatalf("record = %v", redactPassword(h.record()))
	}
}

func TestDeclaringCollectionsStandsEvenWhenTheRecordCannotBeMadeYet(t *testing.T) {
	h := newMongoUsersHarness(t).withEngine()
	h.kube.NoClusterCA = true
	if err := h.declare(ordersCollection); err != nil {
		t.Fatalf("a declaration failed because the gateway is not ready: %v", err)
	}
	if got, _ := h.svc.DeclaredDocumentCollections(mongoProject); got != ordersCollection {
		t.Error("the declaration was not kept")
	}
	if h.record() != nil {
		t.Error("a record was made without a CA")
	}
}

func TestDeclaringNoCollectionsMakesNoRecord(t *testing.T) {
	h := newMongoUsersHarness(t).withEngine()
	if err := h.declare(`[]`); err != nil {
		t.Fatal(err)
	}
	if h.record() != nil || len(h.kube.ExecStdin) != 0 {
		t.Error("an empty declaration made a login")
	}
}

type documentRecordLeader struct {
	leads bool
	err   error
}

func (l documentRecordLeader) IsLeader(context.Context) (bool, error) { return l.leads, l.err }

func TestTheRecordSyncRunsOnlyOnTheLeaderAndOnlyWithTheFeature(t *testing.T) {
	cases := []struct {
		name   string
		leader documentRecordLeader
		on     bool
		want   bool
	}{
		{"leader, feature on", documentRecordLeader{leads: true}, true, true},
		{"not the leader", documentRecordLeader{}, true, false},
		{"leadership unknown", documentRecordLeader{err: errors.New("lock lost")}, true, false},
		{"feature off", documentRecordLeader{leads: true}, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newMongoUsersHarness(t)
			if err := h.declare(ordersCollection); err != nil {
				t.Fatal(err)
			}
			if c.on {
				h.withEngine()
			}
			h.svc.syncDocumentRecordsIfLeader(context.Background(), c.leader)
			if made := h.record() != nil; made != c.want {
				t.Errorf("record made = %v, want %v", made, c.want)
			}
		})
	}
}

func TestTheRecordSyncReportsRefusalsOncePerProject(t *testing.T) {
	h := newMongoUsersHarness(t).withEngine()
	var logged []string
	h.svc.syncLog = func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
	for range 3 {
		h.svc.syncDocumentRecordsIfLeader(context.Background(), documentRecordLeader{leads: true})
	}
	refusals := 0
	for _, line := range logged {
		if strings.Contains(line, mongoProject) && strings.Contains(line, "refused") {
			refusals++
		}
	}
	if refusals != 1 {
		t.Errorf("%d refusal lines, want 1: %q", refusals, logged)
	}
}

func TestTheRecordSyncStopsWithItsContext(t *testing.T) {
	h := newMongoUsersHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	stop := h.svc.StartDocumentRecordSync(ctx, documentRecordLeader{}, time.Millisecond)
	cancel()
	stop()
}

func TestASyncRefusesADatabaseNameTheEngineWouldRefuse(t *testing.T) {
	for _, name := range []string{"bad name", "", "a.b", strings.Repeat("d", 64), "db;drop"} {
		h := newMongoUsersHarness(t)
		if err := h.declare(ordersCollection); err != nil {
			t.Fatal(err)
		}
		inst, _ := h.store.FindByProjectID(mongoProject)
		inst.DatabaseName = name
		if err := h.store.Update(inst); err != nil {
			t.Fatal(err)
		}
		if _, err := h.sync(); !errors.Is(err, ErrDocumentDatabaseName) {
			t.Errorf("%q: err = %v", name, err)
		}
		if len(h.kube.ExecStdin) != 0 || h.record() != nil {
			t.Errorf("%q: a refused name changed something", name)
		}
	}
}

func TestASyncRefusesACAThatHoldsNoCertificate(t *testing.T) {
	h := newMongoUsersHarness(t)
	if err := h.declare(ordersCollection); err != nil {
		t.Fatal(err)
	}
	h.kube.Secrets[mongoNamespace+"/"+mongoProject+"-postgres-ca"] = map[string][]byte{"ca.crt": []byte("not a certificate")}
	if _, err := h.sync(); !errors.Is(err, ErrDocumentCAMissing) {
		t.Fatalf("err = %v", err)
	}
	if len(h.kube.ExecStdin) != 0 || h.record() != nil {
		t.Error("a CA with no certificate changed something")
	}
}

func TestASyncReplacesAnEngineLoginThatTheDatabaseNoLongerHas(t *testing.T) {
	h := newMongoUsersHarness(t)
	if err := h.declare(ordersCollection); err != nil {
		t.Fatal(err)
	}
	if _, err := h.sync(); err != nil {
		t.Fatal(err)
	}
	before := len(h.kube.ExecStdin)
	// A database restored in place from an older backup has no such login.
	h.kube.ExecError[mongoPrimary] = errors.New("ERROR: " + notAMongoUserMessage)
	_, err := h.sync()
	if err == nil {
		t.Fatal("the mock fails every statement, so the rebuild cannot finish")
	}
	rebuilt := h.kube.ExecStdin[before:]
	if len(rebuilt) < 2 || !strings.Contains(rebuilt[len(rebuilt)-1], "CREATE ROLE") {
		t.Errorf("no rebuild was tried: %d statements after the check", len(rebuilt))
	}
}

func TestASyncNeverReplacesAWorkingLoginBecauseACheckFailed(t *testing.T) {
	h := newMongoUsersHarness(t)
	if err := h.declare(ordersCollection); err != nil {
		t.Fatal(err)
	}
	if _, err := h.sync(); err != nil {
		t.Fatal(err)
	}
	password, before := h.record()["password"], len(h.kube.ExecStdin)
	h.kube.ExecError[mongoPrimary] = errors.New("connection refused")
	if _, err := h.sync(); err == nil {
		t.Fatal("a failed check was reported as synced")
	}
	for _, statement := range h.kube.ExecStdin[before:] {
		if strings.Contains(statement, "CREATE ROLE") || strings.Contains(statement, "DROP ROLE") {
			t.Errorf("a failed check was followed by a change: %s", statement)
		}
	}
	if h.record()["password"] != password {
		t.Error("the password was replaced")
	}
}

func TestTheRecordNamesTheGatewayByDNSNameNeverByAnIP(t *testing.T) {
	h := newMongoUsersHarness(t)
	if err := h.declare(ordersCollection); err != nil {
		t.Fatal(err)
	}
	if _, err := h.sync(); err != nil {
		t.Fatal(err)
	}
	if net.ParseIP(h.record()["host"]) != nil {
		t.Errorf("host %q is an IP literal", h.record()["host"])
	}
	for _, ip := range []string{"10.1.2.3", "::1", "2001:db8::1", "127.0.0.1", "127.1", "2130706433", "0x7f000001", "0177.0.0.1", "fe80::1%eth0", "[::1]", "::ffff:10.0.0.1", "10.1.2.3.", "gw..svc", "-gw", "", "1.2.3.4.5", "9a.0b"} {
		if err := requireDNSName(ip, "p"); !errors.Is(err, ErrDocumentHostIsIP) {
			t.Errorf("%s: %v", ip, err)
		}
	}
	for _, name := range []string{"gw.ns.svc.cluster.local", "excalibase-proj-abc123-db", "proj-x-documentdb.org-doc-proj-x.svc.cluster.local", "proj-x-documentdb.3f2a9c1e-7b4d-4e8a-9a10-5c6d7e8f9a0b-proj-x.svc.cluster.local", "9a.0b.svc"} {
		if err := requireDNSName(name, "p"); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := requireDNSName("gw.ns.svc.cluster.local", "p"); err != nil {
		t.Errorf("a DNS name: %v", err)
	}
}

func TestEveryRecordWriteAnnouncesACredentialChange(t *testing.T) {
	h := newMongoUsersHarness(t).withEngine()
	events := &fakePolicyPublisher{}
	h.svc.SetProjectEventPublisher(events)
	if err := h.declare(ordersCollection); err != nil {
		t.Fatal(err)
	}
	created := len(events.events)
	if created == 0 || events.events[0].Kind != domain.CredentialChangeKind || events.events[0].Resource != domain.DocumentRecordCredential {
		t.Fatalf("filing the record announced %v", events.events)
	}
	if err := h.declare(`[{"name":"users"}]`); err != nil {
		t.Fatal(err)
	}
	if len(events.events) <= created {
		t.Error("new collections in a filed record were not announced, the engine would keep serving the old ones")
	}
	settled := len(events.events)
	if _, err := h.sync(); err != nil || len(events.events) != settled {
		t.Errorf("a sync that changed nothing announced something: %v", err)
	}
}

func TestASyncServesTheDeclarationFiledWhileItWaitedForTheLease(t *testing.T) {
	h := newMongoUsersHarness(t)
	if err := h.declare(ordersCollection); err != nil {
		t.Fatal(err)
	}
	if _, err := h.sync(); err != nil {
		t.Fatal(err)
	}
	newer := `[{"name":"users"}]`
	h.vault.afterGetPath = documentCollectionsVaultPath(mongoProject)
	h.vault.afterGet = func() {
		h.vault.data[documentCollectionsVaultPath(mongoProject)] = map[string]string{collectionsKey: newer}
	}
	if _, err := h.sync(); err != nil {
		t.Fatal(err)
	}
	if h.record()["collections"] != newer {
		t.Errorf("the sync wrote the declaration it read before the lease: %q", h.record()["collections"])
	}
}

func TestASuspendedOrganisationsProjectIsSkippedByTheBackfill(t *testing.T) {
	h := newMongoUsersHarness(t)
	if err := h.declare(ordersCollection); err != nil {
		t.Fatal(err)
	}
	inst, err := h.svc.GetInstance(mongoProject)
	if err != nil {
		t.Fatal(err)
	}
	suspended := map[string]bool{inst.OrgID: true}
	h.svc.SetOrgGuard(orgguard.New(h.store, func(context.Context) (map[string]bool, error) { return suspended, nil }))
	byProject, _ := backfillByProject(t, h)
	if got := byProject[mongoProject]; got.Outcome != DocumentRecordSkipped || !strings.Contains(got.Reason, "suspended") {
		t.Errorf("suspended organisation: %+v", got)
	}
	if h.record() != nil || len(h.kube.ExecStdin) != 0 {
		t.Error("a suspended organisation's cluster was touched")
	}
}

func TestASyncRebuildsARecordThatCarriesAKeyTheEngineRefuses(t *testing.T) {
	h := newMongoUsersHarness(t)
	if err := h.declare(ordersCollection); err != nil {
		t.Fatal(err)
	}
	if _, err := h.sync(); err != nil {
		t.Fatal(err)
	}
	password := h.record()["password"]
	h.record()["uri"] = "mongodb://elsewhere"
	outcome, err := h.sync()
	if err != nil || outcome != DocumentRecordUpdated {
		t.Fatalf("outcome %q err %v", outcome, err)
	}
	if _, has := h.record()["uri"]; has || h.record()["password"] != password {
		t.Errorf("record = %v", redactPassword(h.record()))
	}
}

func TestASyncPutsBackAPeerLineTheClusterLost(t *testing.T) {
	h := newMongoUsersHarness(t)
	if err := h.declare(ordersCollection); err != nil {
		t.Fatal(err)
	}
	if _, err := h.sync(); err != nil {
		t.Fatal(err)
	}
	cluster, err := h.kube.GetCRD(context.Background(), k8s.CNPGClusterGVR, mongoNamespace, mongoProject+"-postgres")
	if err != nil {
		t.Fatal(err)
	}
	before := len(h.peerLines(t))
	kept := []string{}
	for _, line := range h.peerLines(t) {
		if !strings.Contains(line, domain.DocumentEngineLogin) {
			kept = append(kept, line)
		}
	}
	if err := unstructured.SetNestedStringSlice(cluster.Object, kept, "spec", "postgresql", "pg_ident"); err != nil {
		t.Fatal(err)
	}
	if err := h.kube.UpdateCRD(context.Background(), k8s.CNPGClusterGVR, mongoNamespace, cluster); err != nil {
		t.Fatal(err)
	}
	if _, err := h.sync(); err != nil {
		t.Fatal(err)
	}
	if len(kept) >= before || !strings.Contains(strings.Join(h.peerLines(t), "\n"), domain.DocumentEngineLogin) {
		t.Error("the engine login's peer line was not put back")
	}
}

func TestAStandingThatCannotBeReadRefusesTheProjectAndTouchesNothing(t *testing.T) {
	h := newMongoUsersHarness(t)
	if err := h.declare(ordersCollection); err != nil {
		t.Fatal(err)
	}
	h.svc.SetOrgGuard(orgguard.New(h.store, func(context.Context) (map[string]bool, error) { return nil, errors.New("lookup down") }))
	byProject, _ := backfillByProject(t, h)
	if got := byProject[mongoProject]; got.Outcome != DocumentRecordRefused || !strings.Contains(got.Reason, "standing unavailable") {
		t.Errorf("standing unreadable: %+v", got)
	}
	if h.record() != nil || len(h.kube.ExecStdin) != 0 {
		t.Error("a project whose standing could not be read was touched")
	}
}

// blockingExec is a Kubernetes client whose exec hangs until its context ends.
type blockingExec struct{ *k8s.MockClient }

func (b blockingExec) ExecInPodStdin(ctx context.Context, _, _, _ string, _ []string, _ string) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

// returnsWithin runs work off the test goroutine and hands its result back, so the test
// goroutine alone calls t.Fatal and t.Error.
func returnsWithin[T any](t *testing.T, limit time.Duration, work func() T) T {
	t.Helper()
	done := make(chan T, 1)
	go func() { done <- work() }()
	select {
	case result := <-done:
		return result
	case <-time.After(limit):
		t.Fatal("the work outlived its budget and kept the project lease")
		var none T
		return none
	}
}

func TestAHungExecDoesNotOutliveTheProjectBudget(t *testing.T) {
	h := newMongoUsersHarness(t)
	if err := h.declare(ordersCollection); err != nil {
		t.Fatal(err)
	}
	h.svc.k8sClient = blockingExec{h.kube}
	h.svc.documentRecordBudget = 50 * time.Millisecond
	results := returnsWithin(t, 5*time.Second, func() []DocumentBackfillResult {
		found, _ := h.svc.BackfillDocumentEngineRecords(context.Background())
		return found
	})
	refused := false
	for _, result := range results {
		refused = refused || (result.ProjectID == mongoProject && result.Outcome == DocumentRecordRefused)
	}
	if !refused {
		t.Errorf("hung sync: %+v", results)
	}
	if _, release, err := h.svc.holdMongoUsers(context.Background(), mongoProject); err != nil {
		t.Errorf("the project lease was kept: %v", err)
	} else {
		release()
	}
}

func TestAHungExecDoesNotHoldADeclareBeyondTheBudget(t *testing.T) {
	h := newMongoUsersHarness(t).withEngine()
	h.svc.k8sClient = blockingExec{h.kube}
	h.svc.documentRecordBudget = 50 * time.Millisecond
	err := returnsWithin(t, 5*time.Second, func() error { return h.declare(ordersCollection) })
	if err != nil {
		t.Errorf("the declaration must stand when the record cannot be made: %v", err)
	}
}
