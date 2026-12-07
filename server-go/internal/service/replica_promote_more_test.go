package service

import (
	"context"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/tenantcert"
)

func (p *promotable) clusterKey() string {
	return p.replica.Namespace + "/" + p.replica.Infra.PostgresCluster()
}

// The selector of the logins the promoted database closes is the prefix the source gives them, with the underscore
// escaped: an unescaped one matches any character, and a customer's "replicator" would be locked out.
func TestCloseCarriedRolesSQL_NamesOnlyReplicationRolesOfThePrefix(t *testing.T) {
	escaped := strings.ReplaceAll(k8s.StreamingRolePrefix, "_", `\_`)
	if !strings.Contains(closeCarriedRolesSQL, "LIKE '"+escaped+"%'") {
		t.Errorf("the selector is not the escaped prefix %q: %s", escaped, closeCarriedRolesSQL)
	}
	if !strings.Contains(closeCarriedRolesSQL, "AND rolreplication") {
		t.Errorf("a role that cannot replicate is selected: %s", closeCarriedRolesSQL)
	}
}

// A subscription is altered in the database it belongs to: the promotion lists those databases and runs the
// script in each, naming the database as an argument that cannot be read as an option.
func TestConninfoQuoted_EscapesTheTwoCharactersLibpqReads(t *testing.T) {
	cases := map[string]string{`plain`: `'plain'`, `a=b`: `'a=b'`, `it's`: `'it\'s'`, `back\slash`: `'back\\slash'`, `postgresql://x/y`: `'postgresql://x/y'`}
	for in, want := range cases {
		if got := conninfoQuoted(in); got != want {
			t.Errorf("%q quoted as %s, want %s", in, got, want)
		}
	}
}

func TestSuperuserPsql_NamesTheDatabaseAsOneArgument(t *testing.T) {
	got := strings.Join(superuserPsql(`-x "db"`, "role=ab"), "\x00")
	want := strings.Join([]string{"psql", "-U", "postgres", `--dbname=dbname='-x "db"'`, "-v", "role=ab", "-q", "-v", "ON_ERROR_STOP=1", "-f", "-"}, "\x00")
	if got != want {
		t.Errorf("argv %q, want %q", got, want)
	}
	if strings.Contains(strings.Join(superuserPsql(""), " "), "dbname") {
		t.Error("a script with no database still names one")
	}
}

func TestCloseCarriedLogins_RunsTheSubscriptionScriptInEachDatabaseThatHoldsOne(t *testing.T) {
	p := newPromotable(t)
	prefix := p.kube.ExecAnswer
	p.kube.ExecAnswer = func(cmd []string) (string, error) {
		if strings.Contains(strings.Join(cmd, " "), "pg_subscription") {
			return hex.EncodeToString([]byte("shop")) + "\n" + hex.EncodeToString([]byte(`we"ird`)) + "\n", nil
		}
		return prefix(cmd)
	}
	if _, err := p.promote(t); err != nil {
		t.Fatal(err)
	}
	for _, database := range []string{"shop", `we"ird`} {
		found := false
		for _, command := range p.kube.ExecCommands {
			if strings.Contains(command, "--dbname=dbname='"+database+"' ") {
				found = true
			}
		}
		if !found {
			t.Errorf("no script ran in the database %q: %v", database, p.kube.ExecCommands)
		}
	}
}

// B1/B4: the live cluster is read and replaced under its version, and nothing of its size is rebuilt, whatever
// the source's plan has become.
func TestPromoteReplica_ChangesTheLiveClusterOnlyAndNeverAsksForANewSize(t *testing.T) {
	p := newPromotable(t)
	before := p.kube.CRDs[p.clusterKey()].DeepCopy()
	moved := p.source.Clone()
	moved.Tier = domain.Free
	if err := p.svc.store.Update(moved); err != nil {
		t.Fatal(err)
	}
	if _, err := p.promote(t); err != nil {
		t.Fatal(err)
	}
	if p.call("UpdateCRD:"+p.clusterKey()) != 1 || p.call("GetCRD:"+p.clusterKey()) < 1 {
		t.Errorf("the cluster was not read then replaced once: %v", p.kube.Calls)
	}
	after := p.kube.CRDs[p.clusterKey()].DeepCopy()
	for _, object := range []*unstructured.Unstructured{before, after} {
		unstructured.RemoveNestedField(object.Object, "spec", "replica", "enabled")
		unstructured.RemoveNestedField(object.Object, "spec", "postgresql", "pg_hba")
		unstructured.RemoveNestedField(object.Object, "spec", "plugins")
		unstructured.RemoveNestedField(object.Object, "metadata", "resourceVersion")
		unstructured.RemoveNestedField(object.Object, "metadata", "annotations")
		unstructured.RemoveNestedField(object.Object, "status")
	}
	if jsonOfObject(before) != jsonOfObject(after) {
		t.Errorf("the promotion changed more than the switch, the logins and the archiver:\n%s\nwas\n%s", jsonOfObject(after), jsonOfObject(before))
	}
}

func jsonOfObject(obj *unstructured.Unstructured) string {
	out, _ := obj.MarshalJSON()
	return string(out)
}

func TestPromoteReplica_ASwitchThatRacesAnotherWriterIsReadAndRetried(t *testing.T) {
	p := newPromotable(t)
	p.kube.UpdateCRDConflicts = 2
	if _, err := p.promote(t); err != nil {
		t.Fatalf("a conflict ended the promotion: %v", err)
	}
	if p.call("GetCRD:"+p.clusterKey()) < 3 {
		t.Errorf("each conflict must read the cluster again: %v", p.kube.Calls)
	}
}

// B3: a promoted database is backed up as a project of its plan is.
func TestPromoteReplica_SetsBackupsUpAsANewProjectsAre(t *testing.T) {
	p := newPromotable(t)
	if _, err := p.promote(t); err != nil {
		t.Fatal(err)
	}
	ns := p.replica.Namespace
	if _, ok := p.kube.Secrets[ns+"/"+k8s.BackupCredentialsSecretName]; !ok {
		t.Error("the project's own backup credential was not filed")
	}
	if _, ok := p.kube.CRDs[ns+"/"+p.replica.Infra.BackupObjectStore()]; !ok {
		t.Errorf("no ObjectStore: %v", p.kube.Calls)
	}
	plugins, _, _ := unstructured.NestedSlice(p.kube.CRDs[p.clusterKey()].Object, "spec", "plugins")
	if len(plugins) != 1 {
		t.Errorf("the cluster does not archive: %v", plugins)
	}
	scheduled, ok := p.kube.CRDs[ns+"/"+p.replica.Infra.ScheduledBackup()]
	if !ok {
		t.Fatalf("no scheduled backup: %v", p.kube.Calls)
	}
	if now, _, _ := unstructured.NestedBool(scheduled.Object, "spec", "immediate"); !now {
		t.Errorf("the first backup is not taken at once: %v", scheduled.Object["spec"])
	}
	row, _ := p.svc.store.FindByProjectID(p.replica.ProjectID)
	if row.BackupEnabled == nil || !*row.BackupEnabled || row.BackupSchedule == "" || row.BackupRetentionDays == nil {
		t.Errorf("the row records no backups: %v %q %v", row.BackupEnabled, row.BackupSchedule, row.BackupRetentionDays)
	}
	if p.callAt("ApplyCRD:"+ns+"/"+p.replica.Infra.BackupObjectStore()) > p.callAt("UpdateCRD:"+p.clusterKey()) {
		t.Error("the cluster names an ObjectStore that does not exist yet")
	}
	if p.callAt("ApplyCRD:"+ns+"/"+p.replica.Infra.ScheduledBackup()) < p.callAt("ExecInPod:") {
		t.Error("the first backup is scheduled before the database accepts writes")
	}
}

func TestPromoteReplica_RefusesWhenThePlatformHasNoBackupStoreAndChangesNothing(t *testing.T) {
	p := newPromotable(t)
	if err := p.svc.SetBackupDefaults(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := p.promote(t); !errors.Is(err, ErrPromotionNoBackupStore) {
		t.Fatalf("err %v", err)
	}
	if p.call("UpdateCRD:") != 0 || p.call("ApplyCRD:") != 0 || p.call("RemoveReplicaStreamingAccess:") != 0 {
		t.Errorf("a refused promotion changed the cluster: %v", p.kube.Calls)
	}
	if row, _ := p.svc.store.FindByProjectID(p.replica.ProjectID); !row.IsReadReplica() {
		t.Error("a refused promotion changed the row")
	}
}

func TestPromoteReplica_AnAttemptThatRunsAgainDoesNotMintOrScheduleTwice(t *testing.T) {
	p := newPromotable(t)
	failing := true
	p.svc.SetCredentialVerifier(&fakeRoleVerifier{accept: func(string, string) error {
		if failing {
			return errors.New("the database refused the login")
		}
		return nil
	}})
	if _, err := p.promote(t); !errors.Is(err, ErrPromotionUnfinished) {
		t.Fatalf("the first attempt: %v", err)
	}
	failing = false
	if _, err := p.promote(t); err != nil {
		t.Fatalf("the second attempt: %v", err)
	}
	if p.call("CreateSecret:"+p.replica.Namespace+"/"+k8s.BackupCredentialsSecretName) != 1 {
		t.Errorf("the backup credential was minted twice: %v", p.kube.Calls)
	}
	if p.call("ApplyCRD:"+p.replica.Namespace+"/"+p.replica.Infra.BackupObjectStore()) > 1 {
		t.Errorf("the object store was applied twice: %v", p.kube.Calls)
	}
}

// B5: the owner Secret CloudNativePG writes for a bootstrapped cluster is made, so a later rotation keeps it.
func TestPromoteReplica_MakesTheOwnerSecretSoARotationKeepsIt(t *testing.T) {
	p := newPromotable(t)
	if _, ok := p.kube.Secrets[p.replica.Namespace+"/"+clusterOwnerSecretName(p.replica.ProjectID)]; ok {
		t.Fatal("a replica already has an owner secret, so the test proves nothing")
	}
	if _, err := p.promote(t); err != nil {
		t.Fatal(err)
	}
	name := p.replica.Namespace + "/" + clusterOwnerSecretName(p.replica.ProjectID)
	secret, ok := p.kube.Secrets[name]
	if !ok || string(secret["username"]) != "owner1" {
		t.Fatalf("owner secret %v", secret)
	}
	owner := p.vault.data[vaultCredentialPath(p.replica.ProjectID, roleAdmin)]
	if string(secret["password"]) != owner["password"] {
		t.Error("the owner secret does not hold the owner's own password")
	}
	if !strings.Contains(string(secret["uri"]), owner["password"]) && !strings.Contains(string(secret["uri"]), "%") {
		t.Errorf("the connection uri does not carry the password: %s", secret["uri"])
	}
	if _, err := p.svc.RotateCredentials(context.Background(), p.replica.ProjectID); err != nil {
		t.Fatalf("a rotation after promotion: %v", err)
	}
	rotated := p.vault.data[vaultCredentialPath(p.replica.ProjectID, roleAdmin)]
	if string(p.kube.Secrets[name]["password"]) != rotated["password"] || rotated["password"] == owner["password"] {
		t.Error("the rotation did not keep the owner secret on the new password")
	}
}

func TestPromoteReplica_RemovesTheStreamingSecretsOnceTheRowHasFlipped(t *testing.T) {
	p := newPromotable(t)
	names := replicaSecretsOf(p.replica)
	ns := p.replica.Namespace
	if _, ok := p.kube.Secrets[ns+"/"+names.password]; !ok {
		t.Fatal("no streaming secret to remove")
	}
	if _, err := p.promote(t); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{names.password, names.ca} {
		if _, left := p.kube.Secrets[ns+"/"+name]; left {
			t.Errorf("%s was left in the promoted database's namespace", name)
		}
	}
}

func TestPromoteReplica_AnUnfinishedPromotionKeepsItsStreamingSecrets(t *testing.T) {
	p := newPromotable(t)
	p.kube.ExecAnswer = func([]string) (string, error) { return "t\n", nil }
	if _, err := p.promote(t); !errors.Is(err, ErrPromotionUnfinished) {
		t.Fatalf("err %v", err)
	}
	if _, ok := p.kube.Secrets[p.replica.Namespace+"/"+replicaSecretsOf(p.replica).password]; !ok {
		t.Error("the streaming secret went before the row flipped")
	}
}

func TestPromoteReplica_ALoginThatSignsInByCertificateLosesThePasswordItCarried(t *testing.T) {
	p := newPromotable(t)
	record := p.vault.data[vaultCredentialPath(replicaSrcID, roleApp)]
	record[tenantcert.FieldCert], record[tenantcert.FieldKey], record[tenantcert.FieldRootCert] = "cert", "key", "root"
	if _, err := p.promote(t); err != nil {
		t.Fatal(err)
	}
	cleared := slices.ContainsFunc(p.kube.ExecStdin, func(sql string) bool {
		return strings.Contains(sql, "PASSWORD NULL") && strings.Contains(sql, `\gexec`)
	})
	named := slices.ContainsFunc(p.kube.ExecCommands, func(command string) bool {
		return strings.Contains(command, "role="+hex.EncodeToString([]byte(roleApp)))
	})
	if !cleared || !named {
		t.Errorf("the certificate login keeps the source's password: %v %v", p.kube.ExecStdin, p.kube.ExecCommands)
	}
}

// A rotation of the source's read-only login must not be filed into a replica that is already switched.
func TestRefileSkipsAReplicaWhoseClusterIsAlreadySwitchedOff(t *testing.T) {
	p := newPromotable(t)
	live, _ := p.kube.GetCRD(context.Background(), k8s.CNPGClusterGVR, p.replica.Namespace, p.replica.Infra.PostgresCluster())
	_ = unstructured.SetNestedField(live.Object, false, "spec", "replica", "enabled")
	if err := p.kube.UpdateCRD(context.Background(), k8s.CNPGClusterGVR, p.replica.Namespace, live); err != nil {
		t.Fatal(err)
	}
	p.vault.data[vaultCredentialPath(replicaSrcID, roleReader)]["password"] = "rotated"
	outcome := p.svc.refileReplicaReaders(context.Background(), p.source, []string{roleReader})
	if len(outcome.Stale) != 0 {
		t.Errorf("stale %v", outcome.Stale)
	}
	if p.vault.data[vaultCredentialPath(p.replica.ProjectID, roleReader)]["password"] == "rotated" {
		t.Error("the source's new reader password was filed into a replica that is being promoted")
	}
}

func TestPromoteReplica_TheWaitIsBoundedByTheClockTheTestSets(t *testing.T) {
	// Run alone (a CI shard picks tests by name), it must still see the clock the setup sets.
	newPromotable(t)
	if replicaPromoteWait > time.Second {
		t.Fatalf("a test would wait %s", replicaPromoteWait)
	}
}
