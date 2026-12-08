package service

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/tenantcert"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

const (
	rotProject   = "rot-db"
	rotNamespace = "org1-rot-db"
	rotPod       = "org1-rot-db/rot-db-postgres-1"
	rotOwner     = "rot_owner"

	rotAdminPending = "projects/rot-db/credentials/pending/admin"
	rotAdminCurrent = "projects/rot-db/credentials/admin"
	rotAuthCurrent  = "projects/rot-db/credentials/auth_admin"
	rotAppCurrent   = "projects/rot-db/credentials/excalibase_app"
	rotPendingPart  = "/credentials/pending/"
)

// fakeRoleVerifier stands in for the connection that proves a password opens
// the project's database. accept answers the way postgres would.
type fakeRoleVerifier struct {
	accept func(username, password string) error
	calls  int
}

func (f *fakeRoleVerifier) VerifyRole(_ context.Context, _ *domain.DatabaseInstance, username, password, _ string) error {
	f.calls++
	if f.accept == nil {
		return nil
	}
	return f.accept(username, password)
}

type rotationHarness struct {
	svc      *ProvisioningService
	store    *storage.FileSystemStore
	failing  *failingStore
	vault    *fakeVault
	kube     *k8s.MockClient
	verifier *fakeRoleVerifier
	events   *fakePolicyPublisher
}

func newRotationHarness(t *testing.T) *rotationHarness {
	t.Helper()
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	port := 5432
	if err := store.Create(&domain.DatabaseInstance{
		ProjectID: rotProject, OrgID: "org1", Namespace: rotNamespace,
		DBType: domain.PostgreSQL, Tier: domain.Free, Status: "ACTIVE",
		Host: "h.local", Port: &port, DatabaseName: "app",
		Username: rotOwner, Password: testutil.FixturePassword(rotOwner), SSLMode: "require",
	}); err != nil {
		t.Fatalf("seed project: %v", err)
	}

	h := &rotationHarness{
		store:    store,
		failing:  &failingStore{InstanceStore: store},
		vault:    newFakeVault(),
		kube:     k8s.NewMockClient(),
		verifier: &fakeRoleVerifier{},
		events:   &fakePolicyPublisher{},
	}
	h.kube.ExecOutput[rotPod] = "ALTER ROLE"
	h.seedOwnerSecret(rotOwner, testutil.FixturePassword(rotOwner))
	h.kube.CRDs[rotNamespace+"/"+rotProject+"-postgres"] = &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": rotProject + "-postgres", "namespace": rotNamespace},
		"status":   map[string]any{"currentPrimary": rotProject + "-postgres-1"},
	}}
	for path, username := range map[string]string{
		rotAdminCurrent: rotOwner,
		rotAuthCurrent:  roleAuthAdmin,
		rotAppCurrent:   roleApp,
	} {
		h.vault.data[path] = map[string]string{
			"host": "h.local", "port": "5432", "database": "app",
			"username": username, "password": testutil.FixturePassword(username),
		}
	}

	h.svc = NewProvisioningService(h.failing, provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(h.kube, "")), h.kube)
	h.svc.SetVault(h.vault)
	h.svc.SetCredentialVerifier(h.verifier)
	h.svc.SetProjectEventPublisher(h.events)
	return h
}

// pendingPaths lists every pending credential the vault still holds for the
// project, so a test can assert there is no residue.
func (h *rotationHarness) pendingPaths(t *testing.T) []string {
	t.Helper()
	all, err := h.vault.List(vaultCredentialPrefix(rotProject))
	if err != nil {
		t.Fatalf("list credentials: %v", err)
	}
	var pending []string
	for _, p := range all {
		if strings.Contains(p, rotPendingPart) {
			pending = append(pending, p)
		}
	}
	return pending
}

// onlyTheSeededPasswordsWork models a database whose roles still hold the
// passwords the harness seeded — nothing this rotation minted opens it.
func (h *rotationHarness) onlyTheSeededPasswordsWork() func(string, string) error {
	live := map[string]string{
		rotOwner:      testutil.FixturePassword(rotOwner),
		roleAuthAdmin: testutil.FixturePassword(roleAuthAdmin),
		roleApp:       testutil.FixturePassword(roleApp),
	}
	return func(username, password string) error {
		if live[username] == password && password != "" {
			return nil
		}
		return errors.New("authentication failed")
	}
}

// currentOwnerPassword is the owner credential the vault holds as current.
func (h *rotationHarness) currentOwnerPassword(t *testing.T) string {
	t.Helper()
	return h.vault.data[rotAdminCurrent]["password"]
}

// refusePromotion makes the vault refuse to replace the owner's current
// credential — the interruption between a proved ALTER and its promotion.
func (h *rotationHarness) refusePromotion() {
	h.svc.SetVault(&promotionRefusingVault{fakeVault: h.vault})
}

func (h *rotationHarness) allowPromotion() { h.svc.SetVault(h.vault) }

type promotionRefusingVault struct{ *fakeVault }

func (v *promotionRefusingVault) Put(p string, d map[string]string) error {
	if p == rotAdminCurrent {
		return errors.New("vault unavailable")
	}
	return v.fakeVault.Put(p, d)
}

// A rotation whose ALTER reached the database but whose promotion failed must
// leave the new password recoverable. The database now wants a value the vault
// does not hold as current, so the only thing standing between the project and an
// operator-run forced rotation is the pending record — and a retry must
// converge on exactly that value rather than minting a third one.
func TestRotateCredentialsLeavesPendingRecoverableWhenPromotionFails(t *testing.T) {
	h := newRotationHarness(t)
	h.refusePromotion()

	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err == nil {
		t.Fatal("rotation must report the failed promotion")
	}

	pending := h.pendingPaths(t)
	if len(pending) != 1 || pending[0] != rotAdminPending {
		t.Fatalf("expected exactly the owner pending credential, got %v", pending)
	}
	recorded := h.vault.data[rotAdminPending]["password"]
	if recorded == "" {
		t.Fatal("the pending credential must carry the password the database now wants")
	}
	if h.currentOwnerPassword(t) == recorded {
		t.Fatal("the vault must not hold the new password as current when the promotion failed")
	}

	h.allowPromotion()
	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err != nil {
		t.Fatalf("retry must converge: %v", err)
	}
	if got := h.currentOwnerPassword(t); got != recorded {
		t.Error("the retry must promote the recorded pending credential, not a fresh one")
	}
	if got := h.vault.data[rotAdminCurrent]["password"]; got != recorded {
		t.Error("the vault copy must hold the promoted credential")
	}
	if left := h.pendingPaths(t); len(left) != 0 {
		t.Errorf("a completed rotation leaves no pending residue, got %v", left)
	}
}

// When the statement never reached the database, the old password is still
// the live one — and the proof of that is the old password itself opening the
// database. Only then is the pending value a residue to clear.
func TestRotateCredentialsRollsBackPendingWhenAlterFails(t *testing.T) {
	h := newRotationHarness(t)
	h.kube.WildcardExecError = errors.New("exec refused")
	h.verifier.accept = h.onlyTheSeededPasswordsWork()

	before := h.currentOwnerPassword(t)
	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err == nil {
		t.Fatal("rotation must report the failed statement")
	}
	if got := h.currentOwnerPassword(t); got != before {
		t.Error("the old credential must stay the stored one")
	}
	if got := h.vault.data[rotAuthCurrent]["password"]; got != testutil.FixturePassword(roleAuthAdmin) {
		t.Error("the vault copy must be untouched")
	}
	if left := h.pendingPaths(t); len(left) != 0 {
		t.Errorf("a failed statement leaves no pending residue, got %v", left)
	}
}

// The dangerous case the rollback rule must not get wrong: an earlier
// attempt's ALTER did land, so the database already requires the pending
// password. On the retry the pod is restarting, so the statement errors and
// nothing verifies — including the recorded credential. A failed statement is
// not evidence that THIS attempt is the one that changed nothing, so the
// pending value is the only thing that still opens the database and it must
// survive.
func TestRotateCredentialsKeepsPendingWhenNeitherCredentialCanBeProved(t *testing.T) {
	h := newRotationHarness(t)
	h.refusePromotion()
	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err == nil {
		t.Fatal("the first attempt must report the failed promotion")
	}
	recorded := h.vault.data[rotAdminPending]["password"]
	if recorded == "" {
		t.Fatal("the first attempt recorded no pending credential")
	}

	// The retry finds a database it cannot reach at all. The roles before the
	// owner already finished, so the owner is the rotation that gets there.
	h.allowPromotion()
	delete(h.vault.data, rotAuthCurrent)
	delete(h.vault.data, rotAppCurrent)
	h.kube.WildcardExecError = errors.New("pod is restarting")
	h.verifier.accept = func(string, string) error { return errors.New("connection refused") }

	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err == nil {
		t.Fatal("a rotation that proved nothing must report it")
	}
	if got := h.vault.data[rotAdminPending]["password"]; got != recorded {
		t.Fatal("the pending credential was discarded while it was the only one that opens the database")
	}
}

// Rotation is a lifecycle operation. It takes the project's lease so it
// cannot interleave with a pause, a resume, a restore or a teardown, and so
// two rotations cannot mint a password over each other's pending record.
func TestRotateCredentialsTakesAndReleasesTheProjectLease(t *testing.T) {
	h := newRotationHarness(t)
	claimer := &countingClaimer{}
	h.svc.SetOperationClaimer(claimer)

	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err != nil {
		t.Fatalf("RotateCredentials: %v", err)
	}
	if claimer.claims != 1 || claimer.releases != 1 {
		t.Fatalf("lease claims=%d releases=%d, want 1 and 1", claimer.claims, claimer.releases)
	}
	if len(claimer.heldNames) != 1 || claimer.heldNames[0] != OperationRotation {
		t.Errorf("lease held as %v, want %s", claimer.heldNames, OperationRotation)
	}
}

// A project another operation already holds is busy. Rotating underneath a
// pause or a teardown would change a password on a database being shut down
// or removed.
func TestRotateCredentialsRefusedWhileAnotherOperationHoldsTheProject(t *testing.T) {
	h := newRotationHarness(t)
	h.svc.SetOperationClaimer(&heldClaimer{})

	_, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("err = %v, want the project-busy refusal", err)
	}
	if len(h.kube.ExecCommands) != 0 {
		t.Error("a refused rotation must not touch the database")
	}
	if left := h.pendingPaths(t); len(left) != 0 {
		t.Errorf("a refused rotation must record nothing, got %v", left)
	}
}

// A lease that cannot be taken at all is not permission to proceed.
func TestRotateCredentialsRefusedWhenTheLeaseCannotBeTaken(t *testing.T) {
	h := newRotationHarness(t)
	h.svc.SetOperationClaimer(&countingClaimer{claimErr: errors.New("platform database unavailable")})

	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err == nil {
		t.Fatal(testExpectedErr)
	}
	if len(h.kube.ExecCommands) != 0 {
		t.Error("a rotation with no lease must not touch the database")
	}
}

// A project on its way out is not one to rotate: the roles behind the
// credential are about to be revoked and the database removed.
func TestRotateCredentialsRefusesAProjectBeingTornDown(t *testing.T) {
	h := newRotationHarness(t)
	if _, err := h.store.BeginDeletion(rotProject, nil); err != nil {
		t.Fatalf("begin deletion: %v", err)
	}

	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err == nil {
		t.Fatal(testExpectedErr)
	}
	if len(h.kube.ExecCommands) != 0 {
		t.Error("a project being torn down must not have its password changed")
	}
}

// A vault read that fails is not "nothing pending". Treating it as such mints
// a second password over the first and leaves whichever one the database took
// recorded nowhere.
func TestRotateCredentialsFailsWhenThePendingRecordCannotBeRead(t *testing.T) {
	h := newRotationHarness(t)
	h.refusePromotion()
	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err == nil {
		t.Fatal("the first attempt must report the failed promotion")
	}
	recorded := h.vault.data[rotAdminPending]["password"]

	h.allowPromotion()
	h.svc.SetVault(&getRefusingVault{fakeVault: h.vault, path: rotAdminPending, refuse: errors.New("vault unreachable")})

	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err == nil {
		t.Fatal("a pending record that cannot be read must fail the rotation")
	}
	if got := h.vault.data[rotAdminPending]["password"]; got != recorded {
		t.Error("the unreadable pending record must be left exactly as it was")
	}
}

// getRefusingVault refuses to read one path, the transient vault outage that
// must never read as an absent record.
type getRefusingVault struct {
	*fakeVault
	path   string
	refuse error
}

func (v *getRefusingVault) Get(p string) (map[string]string, error) {
	if p == v.path {
		return nil, v.refuse
	}
	return v.fakeVault.Get(p)
}

// Each role is announced as it is promoted. Waiting for the whole rotation
// would leave the auth service serving a password the database stopped
// accepting the moment auth_admin was replaced.
func TestRotateCredentialsAnnouncesEachRoleAsItIsPromoted(t *testing.T) {
	h := newRotationHarness(t)
	// The owner is rotated last, and its promotion fails — so the roles before
	// it are promoted and the rotation as a whole does not finish.
	h.refusePromotion()

	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err == nil {
		t.Fatal(testExpectedErr)
	}

	announced := map[string]bool{}
	for _, evt := range h.events.events {
		if evt.Kind != domain.CredentialChangeKind || evt.ProjectID != rotProject {
			t.Fatalf("unexpected event: %+v", evt)
		}
		announced[evt.Resource] = true
	}
	for _, role := range []string{roleAuthAdmin, roleApp} {
		if !announced[role] {
			t.Errorf("%s was replaced but consumers were not told", role)
		}
	}
	if announced[roleAdmin] {
		t.Error("the owner was not promoted, so nothing may be announced for it")
	}
}

// psql echoes the statement it could not run, and that statement carries the
// password. Whatever the database says about a failed ALTER, the value must
// not travel out with it.
func TestRotateCredentialsNeverReportsTheNewPassword(t *testing.T) {
	h := newRotationHarness(t)
	var attempted string
	h.kube.ExecError[rotPod] = nil
	h.verifier.accept = func(_, password string) error {
		attempted = password
		return errors.New("authentication failed")
	}
	h.kube.WildcardExecError = errors.New(`ERROR: syntax error at or near "PASSWORD"`)

	_, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if err == nil {
		t.Fatal(testExpectedErr)
	}
	if attempted == "" {
		t.Fatal("the verifier was never given a password to prove")
	}
	if strings.Contains(err.Error(), attempted) {
		t.Error("the reported error carried the new password")
	}
}

// A database that echoes the statement back gets the value scrubbed out.
func TestRedactSecret(t *testing.T) {
	secret := testutil.FixturePassword("redaction")
	got := redactSecret("ALTER USER x PASSWORD '"+secret+"' failed near '"+secret+"'", secret)
	if strings.Contains(got, secret) {
		t.Error("the secret survived redaction")
	}
	if !strings.Contains(got, redactedMarker) {
		t.Errorf("redaction marker missing: %s", got)
	}
	if redactSecret("nothing to redact", "") != "nothing to redact" {
		t.Error("an empty secret must leave the text alone")
	}
}

// The engine and the auth service cache role credentials with a TTL. A
// rotation they are not told about leaves them holding a dead password for
// the rest of that TTL, so the change event is part of the rotation.
func TestRotateCredentialsPublishesCredentialChange(t *testing.T) {
	h := newRotationHarness(t)

	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err != nil {
		t.Fatalf("RotateCredentials: %v", err)
	}

	if len(h.events.events) != 3 {
		t.Fatalf("expected one change event per rotated role, got %d", len(h.events.events))
	}
	for _, evt := range h.events.events {
		if evt.ProjectID != rotProject || evt.Kind != domain.CredentialChangeKind {
			t.Errorf("unexpected event: project=%s kind=%s", evt.ProjectID, evt.Kind)
		}
		if evt.Op != domain.OpChangeUpdate {
			t.Errorf("op = %q, want one of the documented operations", evt.Op)
		}
		if evt.Resource == "" {
			t.Error("the event must name the role whose credential changed")
		}
	}
}

// A rotation that did not finish must not tell consumers to refresh: they
// would drop a cached credential that is still the working one.
func TestRotateCredentialsPublishesNothingWhenRotationFails(t *testing.T) {
	h := newRotationHarness(t)
	h.kube.WildcardExecError = errors.New("exec refused")
	h.verifier.accept = func(string, string) error { return errors.New("authentication failed") }

	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err == nil {
		t.Fatal(testExpectedErr)
	}
	if len(h.events.events) != 0 {
		t.Errorf("a failed rotation must announce nothing, got %d events", len(h.events.events))
	}
}

// Every role the platform files under the project keeps its vault copy in
// step with the database, owner last — the owner credential is what the API
// hands back, so it is only replaced once the roles behind it are proved.
func TestRotateCredentialsReplacesEveryFiledRoleOwnerLast(t *testing.T) {
	h := newRotationHarness(t)

	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err != nil {
		t.Fatalf("RotateCredentials: %v", err)
	}

	for path, username := range map[string]string{
		rotAuthCurrent:  roleAuthAdmin,
		rotAppCurrent:   roleApp,
		rotAdminCurrent: rotOwner,
	} {
		if h.vault.data[path]["password"] == testutil.FixturePassword(username) {
			t.Errorf("%s was not rotated", path)
		}
		if h.vault.data[path]["username"] != username {
			t.Errorf("%s lost its username", path)
		}
	}
	if h.currentOwnerPassword(t) == testutil.FixturePassword(rotOwner) {
		t.Error("the owner credential was not promoted")
	}

	order := rotatedRoleOrder(t, h.kube.ExecStdin)
	want := []string{roleAuthAdmin, roleApp, rotOwner}
	if len(order) != len(want) {
		t.Fatalf("expected %d roles altered, got %v", len(want), order)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("rotation order = %v, want %v", order, want)
		}
	}
}

// rotatedRoleOrder extracts the role each ALTER named, in call order. It
// decodes only the first encoded argument — never the second, which carries
// the password.
func rotatedRoleOrder(t *testing.T, statements []string) []string {
	t.Helper()
	const marker = "ALTER ROLE %I WITH LOGIN PASSWORD %L', convert_from(decode('"
	var roles []string
	for _, stmt := range statements {
		i := strings.Index(stmt, marker)
		if i < 0 {
			continue
		}
		rest := stmt[i+len(marker):]
		end := strings.Index(rest, "'")
		role, err := hex.DecodeString(rest[:max(end, 0)])
		if end < 0 || err != nil {
			t.Fatalf("malformed ALTER statement in call %d", len(roles))
		}
		roles = append(roles, string(role))
	}
	return roles
}

func TestRotateCredentialsNeverWritesThePasswordIntoTheStatement(t *testing.T) {
	h := newRotationHarness(t)

	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err != nil {
		t.Fatalf("RotateCredentials: %v", err)
	}

	for _, path := range []string{rotAdminCurrent, rotAuthCurrent, rotAppCurrent} {
		passwords := map[string]string{path: h.vault.data[path]["password"]}
		assertNoPassword(t, "the SQL sent to psql", strings.Join(h.kube.ExecStdin, "\n"), passwords)
	}
}

// The Kubernetes API server records every exec command parameter in its audit
// log, and the client puts each one in the request URL. The statement carries
// the password, so it travels on stdin and never as an argument.
func TestRotateCredentialsNeverPutsThePasswordInAnExecArgument(t *testing.T) {
	h := newRotationHarness(t)

	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err != nil {
		t.Fatalf("RotateCredentials: %v", err)
	}

	if len(h.kube.ExecStdin) != 3 {
		t.Fatalf("expected one statement per role on stdin, got %d", len(h.kube.ExecStdin))
	}
	for _, argv := range h.kube.ExecCommands {
		if strings.Contains(argv, "ALTER ") || strings.Contains(argv, "PASSWORD") {
			t.Errorf("the statement reached the exec arguments: %s", argv)
		}
	}
	for _, path := range []string{rotAdminCurrent, rotAuthCurrent, rotAppCurrent} {
		password := h.vault.data[path]["password"]
		for _, argv := range h.kube.ExecCommands {
			if password != "" && strings.Contains(argv, password) {
				t.Error("a rotated password reached the exec arguments")
			}
		}
	}
}

// A role the platform never filed has no credential to rotate and no
// consumer holding one. Altering it would fail on a database that does not
// have the role at all.
func TestRotateCredentialsSkipsRolesWithNoFiledCredential(t *testing.T) {
	h := newRotationHarness(t)
	delete(h.vault.data, rotAppCurrent)

	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err != nil {
		t.Fatalf("RotateCredentials: %v", err)
	}
	if order := rotatedRoleOrder(t, h.kube.ExecStdin); len(order) != 2 {
		t.Errorf("only filed roles are rotated, got %v", order)
	}
	if _, ok := h.vault.data[rotAppCurrent]; ok {
		t.Error("a role with no filed credential must not gain one")
	}
}

// Without a way to connect as the rotated role there is no evidence the new
// password works. Assuming it does is exactly the failure this ticket is
// about, so rotation refuses instead.
func TestRotateCredentialsRefusesWithoutAVerifier(t *testing.T) {
	h := newRotationHarness(t)
	h.svc.SetCredentialVerifier(nil)

	_, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if !errors.Is(err, ErrCredentialRotationUnavailable) {
		t.Fatalf("err = %v, want ErrCredentialRotationUnavailable", err)
	}
	if order := rotatedRoleOrder(t, h.kube.ExecStdin); len(order) != 0 {
		t.Errorf("nothing may be altered without a verifier, got %v", order)
	}
}

// Without a vault there is nowhere durable to record the new password before
// the database is changed, which is the whole recovery story.
func TestRotateCredentialsRefusesWithoutAVault(t *testing.T) {
	h := newRotationHarness(t)
	h.svc.SetVault(nil)

	_, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if !errors.Is(err, ErrCredentialRotationUnavailable) {
		t.Fatalf("err = %v, want ErrCredentialRotationUnavailable", err)
	}
}

// A statement that succeeded may well have changed the password even though
// the verification could not confirm it. Deleting the pending record there
// would strand the project, so it stays for a retry.
func TestRotateCredentialsKeepsPendingWhenVerificationFailsAfterASuccessfulAlter(t *testing.T) {
	h := newRotationHarness(t)
	h.verifier.accept = func(username, _ string) error {
		if username == rotOwner {
			return errors.New("connection reset")
		}
		return nil
	}

	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err == nil {
		t.Fatal("an unverified credential is an error")
	}
	if left := h.pendingPaths(t); len(left) != 1 || left[0] != rotAdminPending {
		t.Fatalf("the unverified credential must stay recoverable, got %v", left)
	}
	if h.currentOwnerPassword(t) != testutil.FixturePassword(rotOwner) {
		t.Error("an unverified credential must not be promoted")
	}
}

// A project not on record cannot be rotated, and nothing may be written
// under its id.
func TestRotateCredentialsUnknownProject(t *testing.T) {
	h := newRotationHarness(t)
	if _, err := h.svc.RotateCredentials(context.Background(), "no-such-project"); err == nil {
		t.Fatal(testExpectedErr)
	}
}

// A vault that cannot be listed cannot say which roles the project has, and
// guessing would either skip a role that needs rotating or ALTER one that
// does not exist. Nothing is touched.
func TestRotateCredentialsRefusesWhenTheVaultCannotBeListed(t *testing.T) {
	h := newRotationHarness(t)
	h.svc.SetVault(&errVault{err: errors.New("vault unreachable")})

	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err == nil {
		t.Fatal(testExpectedErr)
	}
	if order := rotatedRoleOrder(t, h.kube.ExecStdin); len(order) != 0 {
		t.Errorf("nothing may be altered against an unreadable vault, got %v", order)
	}
}

// A vault that refuses the pending write has not recorded the new password,
// so the database must not be changed to it.
func TestRotateCredentialsRefusesWhenThePendingRecordCannotBeWritten(t *testing.T) {
	h := newRotationHarness(t)
	h.svc.SetVault(&putRefusingVault{fakeVault: h.vault, refuse: errors.New("vault read-only")})

	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err == nil {
		t.Fatal(testExpectedErr)
	}
	if order := rotatedRoleOrder(t, h.kube.ExecStdin); len(order) != 0 {
		t.Errorf("nothing may be altered before the password is recorded, got %v", order)
	}
}

// putRefusingVault records credentials normally until the first Put, which it
// refuses — the vault outage a rotation can hit before it touches anything.
type putRefusingVault struct {
	*fakeVault
	refuse error
}

func (v *putRefusingVault) Put(string, map[string]string) error { return v.refuse }

// A rotation with nobody listening still rotates; the announcement is
// optional wiring, not part of the credential's correctness.
func TestRotateCredentialsWithoutAPublisher(t *testing.T) {
	h := newRotationHarness(t)
	h.svc.SetProjectEventPublisher(nil)

	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err != nil {
		t.Fatalf("RotateCredentials: %v", err)
	}
	if h.currentOwnerPassword(t) == testutil.FixturePassword(rotOwner) {
		t.Error("the owner credential must still be promoted")
	}
}

// The verifier reads the SCHEMA_DB_* overrides the schema and migration
// paths use, so a port-forwarded local database is the one proved.
func TestNewTenantRoleVerifierHonoursConnectionOverrides(t *testing.T) {
	t.Setenv("SCHEMA_DB_HOST", "127.0.0.1")
	t.Setenv("SCHEMA_DB_PORT", "15432")
	t.Setenv("SCHEMA_DB_SSLMODE", "disable")

	v := NewTenantRoleVerifier()
	if v.overrides.host != "127.0.0.1" || v.overrides.port != "15432" || v.overrides.sslmode != "disable" {
		t.Errorf("overrides not read from the environment: %+v", v.overrides)
	}
	if v.timeout != defaultProbeTimeout {
		t.Errorf("timeout = %v, want %v", v.timeout, defaultProbeTimeout)
	}
}

// A credential that does not open the database is an error, and the error
// names the role and nothing else — the connection string it was proved
// with carries the password.
func TestTenantRoleVerifierRejectsACredentialThatCannotConnect(t *testing.T) {
	t.Setenv("SCHEMA_DB_HOST", "127.0.0.1")
	// Port 1 has nothing listening, so the connection cannot succeed.
	t.Setenv("SCHEMA_DB_PORT", "1")
	t.Setenv("SCHEMA_DB_SSLMODE", "disable")
	v := NewTenantRoleVerifier()
	v.timeout = 2 * time.Second

	port := 5432
	inst := &domain.DatabaseInstance{
		ProjectID: rotProject, Host: "h.local", Port: &port,
		DatabaseName: "app", SSLMode: "require",
	}
	secret := testutil.FixturePassword("verifier")
	err := v.VerifyRole(context.Background(), inst, roleApp, secret, "")
	if err == nil {
		t.Fatal("a credential that cannot connect must not verify")
	}
	if !strings.Contains(err.Error(), roleApp) {
		t.Errorf("the error must name the role: %v", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Error("the error must not carry the password")
	}
}

// With no environment override the project's own SSL mode is the one used:
// verifying over a different mode than the platform connects with would
// prove the wrong thing.
func TestTenantRoleVerifierFallsBackToTheProjectSSLMode(t *testing.T) {
	v := &TenantRoleVerifier{timeout: time.Millisecond}
	port := 5432
	inst := &domain.DatabaseInstance{
		ProjectID: rotProject, Host: "127.0.0.1", Port: &port,
		DatabaseName: "app", SSLMode: "disable",
	}
	if err := v.VerifyRole(context.Background(), inst, roleApp, testutil.FixturePassword("verifier"), ""); err == nil {
		t.Fatal("no database is listening, so this must not verify")
	}
	if v.overrides.sslmode != "" {
		t.Error("the fallback must not be written back onto the verifier")
	}
}

// A platform role that logs in with its certificate has no password to rotate
// (EXC-410): pg_hba refuses it one, so proving a new one could only fail.
func TestRotateCredentialsLeavesCertificateRolesAlone(t *testing.T) {
	h := newRotationHarness(t)
	for _, path := range []string{rotAuthCurrent, rotAppCurrent} {
		record := h.vault.data[path]
		record[tenantcert.FieldCert] = "CERT-PEM"
		record[tenantcert.FieldKey] = "KEY-PEM"
		record[tenantcert.FieldRootCert] = "CA-PEM"
	}
	before := maps.Clone(h.vault.data[rotAppCurrent])

	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err != nil {
		t.Fatalf("RotateCredentials: %v", err)
	}
	if order := rotatedRoleOrder(t, h.kube.ExecStdin); len(order) != 1 {
		t.Errorf("only the owner has a password to rotate, got %v", order)
	}
	if !maps.Equal(h.vault.data[rotAppCurrent], before) {
		t.Error("the certificate role's record was rewritten")
	}
}

// A database the platform cannot reach is found out before anything changes: the password is not altered
// through the exec path (which does not need the network) and a pending record is not left behind, so the
// customer's recorded password still opens the database and a retry starts clean. One probe, not two.
func TestRotateCredentialsChangesNothingWhenTheDatabaseCannotBeReached(t *testing.T) {
	h := newRotationHarness(t)
	h.verifier.accept = func(string, string) error {
		return fmt.Errorf(namedFormat, ErrDatabaseUnavailable, "rotated credential did not open the project database")
	}

	_, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if !errors.Is(err, ErrDatabaseUnavailable) {
		t.Fatalf("got %v, want ErrDatabaseUnavailable", err)
	}
	if len(h.kube.ExecStdin) != 0 {
		t.Errorf("the password was altered with the database unreachable: %d statements", len(h.kube.ExecStdin))
	}
	if pending := h.pendingPaths(t); len(pending) != 0 {
		t.Errorf("a pending credential was left behind: %v", pending)
	}
	if h.verifier.calls != 1 {
		t.Errorf("%d probes, want 1 (each waits out its own timeout)", h.verifier.calls)
	}
}

// A recorded password the database refuses is no reason to stop: a rotation is how a stale record is mended.
func TestRotateCredentialsStillRunsWhenTheRecordedPasswordIsWrong(t *testing.T) {
	h := newRotationHarness(t)
	h.verifier.accept = func(username, password string) error {
		if password == testutil.FixturePassword(username) {
			return errors.New("authentication failed")
		}
		return nil
	}
	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err != nil {
		t.Fatalf("a wrong recorded password stopped the rotation: %v", err)
	}
}

// Only the role whose check fails is held back: the roles rotated before it stay rotated and the message says so.
func TestRotateCredentialsNamesTheRoleItDidNotChange(t *testing.T) {
	h := newRotationHarness(t)
	h.verifier.accept = func(username, password string) error {
		if username == roleApp && password == testutil.FixturePassword(roleApp) {
			return fmt.Errorf(namedFormat, ErrDatabaseUnavailable, "gone")
		}
		return nil
	}

	_, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if !errors.Is(err, ErrDatabaseUnavailable) || !strings.Contains(err.Error(), roleApp+" password was not changed") {
		t.Fatalf("got %v", err)
	}
	if h.vault.data[rotAuthCurrent]["password"] == testutil.FixturePassword(roleAuthAdmin) {
		t.Error("the role before it should have been rotated")
	}
	if h.vault.data[rotAppCurrent]["password"] != testutil.FixturePassword(roleApp) {
		t.Error("the role that could not be reached was changed")
	}
	for _, path := range h.pendingPaths(t) {
		if strings.HasSuffix(path, "/"+roleApp) {
			t.Errorf("a pending record was left for %s", path)
		}
	}
	if len(h.kube.ExecStdin) != 1 {
		t.Errorf("%d statements ran, want only the first role's", len(h.kube.ExecStdin))
	}
}
