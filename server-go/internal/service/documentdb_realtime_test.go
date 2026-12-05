package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/tenantcert"
)

const documentWatcherImage = "docker.io/excalibase/excalibase-watcher-go@sha256:d22c859ef7ae3ae26b9d0f1d457109dad1bdb337ab1af5cb793201cd6f9d0157"

const documentWatcherRelease = "excalibase-watcher-documentdb"

// documentDBAnswers answers the realtime probes: whether the publication is
// there, and what wal_level the server runs.
type documentDBAnswers struct {
	setUp    bool
	walLevel string
}

func (a documentDBAnswers) answer(cmd []string) (string, error) {
	joined := strings.Join(cmd, " ")
	switch {
	case strings.Contains(joined, config.DocumentDBRealtimePublicationCheckSQL):
		if a.setUp {
			return "t\n", nil
		}
		return "f\n", nil
	case strings.Contains(joined, "pg_drop_replication_slot"):
		if a.setUp {
			return config.DocumentDBWatcherSlot + "\n", nil
		}
		return "", nil
	case strings.Contains(joined, "SHOW wal_level"):
		return a.walLevel + "\n", nil
	}
	return "", nil
}

func ranRealtimeSQL(commands []string) bool {
	for _, statement := range config.DocumentDBRealtimeSQL() {
		if !slices.ContainsFunc(commands, func(command string) bool { return strings.Contains(command, statement) }) {
			return false
		}
	}
	return true
}

func dockerCommands(docker *recordingDocker) []string {
	commands := make([]string, 0, len(docker.execs))
	for _, exec := range docker.execs {
		commands = append(commands, strings.Join(exec.cmd, " "))
	}
	return commands
}

// singleHostDocuments is a single host with both watcher images, the given
// answers and the feature as given.
func singleHostDocuments(t *testing.T, answers documentDBAnswers, on bool) (*registrationHarness, *recordingDocker) {
	t.Helper()
	h := newRegistrationHarness(t)
	docker := newRecordingDocker()
	docker.answer = func(_ string, cmd []string) (string, error) { return answers.answer(cmd) }
	pg := provisioner.NewDockerPostgreSQLProvisioner(docker)
	pg.SetWatcher(provisioner.DockerWatcherConfig{Image: singleHostWatcherImage, DocumentImage: documentWatcherImage,
		NatsURL: "nats://nats:4222", Network: "excalibase-cdc", Stream: "CDC"})
	h.svc.factory = provisioner.NewFactory(pg)
	h.svc.SetDockerClient(docker)
	if on {
		h.svc.SetFeatures(features.NewStatic(features.DocumentDBRealtime))
	}
	return h, docker
}

func singleHostDocumentProject(t *testing.T, h *registrationHarness) *domain.DatabaseInstance {
	t.Helper()
	inst := singleHostProject()
	inst.DocumentDB = true
	inst.StorageSize = "10Gi"
	inst.Status = string(domain.StatusActive)
	record := map[string]string{"host": inst.Host, "port": "5432", "database": "app", "username": roleWatcher, "password": "watcher-pw"}
	if err := h.vault.Put(vaultCredentialPath(inst.ProjectID, roleWatcher), record); err != nil {
		t.Fatal(err)
	}
	if err := h.store.Create(inst); err != nil {
		t.Fatal(err)
	}
	return inst
}

func TestRegistrationStartsTheDocumentWatcherOfASetUpSingleHostProject(t *testing.T) {
	h, docker := singleHostDocuments(t, documentDBAnswers{setUp: true}, true)
	pc := provisioner.NewProvisionContext(nil, nil)
	if err := h.svc.deployWatcher(context.Background(), singleHostRoleSpec(true), pc, tenantcert.Material{}, "watcher-pw"); err != nil {
		t.Fatal(err)
	}
	name := provisioner.DocumentWatcherContainerName(testRegProject)
	if spec, created := docker.specs[name]; !created || spec.Image != documentWatcherImage {
		t.Fatalf("no document watcher: %v", docker.calls)
	}
	if _, rows := docker.specs[provisioner.WatcherContainerName(testRegProject)]; rows {
		t.Fatal("a single host's DocumentDB project got a row watcher")
	}
	if !ranRealtimeSQL(dockerCommands(docker)) {
		t.Fatalf("the watcher's grants were not converged first: %v", dockerCommands(docker))
	}
}

func TestRegistrationStartsNoDocumentWatcherOnAProjectNotSetUp(t *testing.T) {
	h, docker := singleHostDocuments(t, documentDBAnswers{setUp: false}, true)
	pc := provisioner.NewProvisionContext(nil, nil)
	if err := h.svc.deployWatcher(context.Background(), singleHostRoleSpec(true), pc, tenantcert.Material{}, "watcher-pw"); err != nil {
		t.Fatal(err)
	}
	if len(docker.specs) != 0 || ranRealtimeSQL(dockerCommands(docker)) {
		t.Fatalf("a project never set up for realtime was changed: %v", docker.calls)
	}
}

func TestWithTheFeatureOffNoDocumentWatcherStarts(t *testing.T) {
	h, docker := singleHostDocuments(t, documentDBAnswers{setUp: true}, false)
	pc := provisioner.NewProvisionContext(nil, nil)
	if err := h.svc.deployWatcher(context.Background(), singleHostRoleSpec(true), pc, tenantcert.Material{}, "watcher-pw"); err != nil {
		t.Fatal(err)
	}
	if len(docker.calls) != 0 {
		t.Fatalf("feature off, calls %v", docker.calls)
	}
}

func TestResumeRestartsASetUpSingleHostDocumentWatcher(t *testing.T) {
	h, docker := singleHostDocuments(t, documentDBAnswers{setUp: true}, true)
	inst := singleHostDocumentProject(t, h)
	if err := h.svc.RestartReplication(context.Background(), inst); err != nil {
		t.Fatalf("RestartReplication: %v", err)
	}
	if docker.index("start:"+provisioner.DocumentWatcherContainerName(inst.ProjectID)) < 0 {
		t.Fatalf("document watcher not restarted: %v", docker.calls)
	}
}

func TestSettingUpASingleHostProjectRefusesARestartItWasNotAllowed(t *testing.T) {
	h, docker := singleHostDocuments(t, documentDBAnswers{walLevel: "replica"}, true)
	inst := singleHostDocumentProject(t, h)
	_, err := h.svc.EnableDocumentDBRealtime(context.Background(), inst.ProjectID, false)
	if !errors.Is(err, ErrDocumentDBRealtimeNeedsRestart) {
		t.Fatalf("err %v, want the restart named", err)
	}
	if ranRealtimeSQL(dockerCommands(docker)) || len(docker.specs) != 0 || docker.index("stop:") >= 0 {
		t.Fatalf("a refused set-up changed the project: %v", docker.calls)
	}
}

func TestSettingUpASingleHostProjectRestartsOnceThenStartsTheWatcher(t *testing.T) {
	answers := documentDBAnswers{walLevel: "replica"}
	h, docker := singleHostDocuments(t, answers, true)
	inst := singleHostDocumentProject(t, h)
	docker.answer = func(_ string, cmd []string) (string, error) {
		answers.setUp = ranRealtimeSQL(dockerCommands(docker))
		return answers.answer(cmd)
	}
	result, err := h.svc.EnableDocumentDBRealtime(context.Background(), inst.ProjectID, true)
	if err != nil || !result.Restarted {
		t.Fatalf("result %+v err %v", result, err)
	}
	stop := docker.index("stop:" + inst.Namespace)
	watcher := docker.index("create:" + provisioner.DocumentWatcherContainerName(inst.ProjectID))
	if stop < 0 || watcher < 0 || stop > watcher {
		t.Fatalf("the watcher must start after the restart: %v", docker.calls)
	}
}

func TestSettingUpRefusesAProjectWithoutDocuments(t *testing.T) {
	h, docker := singleHostDocuments(t, documentDBAnswers{walLevel: "logical"}, true)
	inst := singleHostDocumentProject(t, h)
	inst.DocumentDB = false
	if err := h.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.EnableDocumentDBRealtime(context.Background(), inst.ProjectID, true); !errors.Is(err, ErrDocumentDBRealtimeNotDocumentDB) {
		t.Fatalf("err %v", err)
	}
	if len(docker.calls) != 0 {
		t.Fatalf("calls %v", docker.calls)
	}
}

// clusterDocuments is Kubernetes with both watcher images, the given
// answers, the feature on and a DocumentDB project whose primary is known.
func clusterDocuments(t *testing.T, answers documentDBAnswers) (*registrationHarness, *domain.DatabaseInstance, *fakeNatsCredStore) {
	t.Helper()
	h := newRegistrationHarness(t)
	pg := provisioner.NewPostgreSQLProvisioner(h.kube, "/charts/excalibase-watcher")
	pg.SetWatcherImage("excalibase/excalibase-watcher-go:1.0.0")
	pg.SetDocumentWatcherImage("excalibase/excalibase-watcher-go:main-b1e6eae@sha256:d22c859ef7ae3ae26b9d0f1d457109dad1bdb337ab1af5cb793201cd6f9d0157")
	h.svc.factory = provisioner.NewFactory(pg)
	nats := newFakeNatsCredStore()
	h.svc.SetNatsCredentialMinter(NewNatsCredentialMinter(nats))
	h.svc.SetFeatures(features.NewStatic(features.DocumentDBRealtime))
	h.kube.ExecAnswer = answers.answer
	inst := restoredInstance()
	inst.DocumentDB = true
	inst.Status = string(domain.StatusActive)
	domain.BackfillInfra(inst)
	if err := h.store.Create(inst); err != nil {
		t.Fatal(err)
	}
	seedWatcherRecord(t, h, inst.ProjectID)
	cluster := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": inst.ProjectID + "-postgres", "namespace": inst.Namespace},
		"status":   map[string]any{"currentPrimary": inst.ProjectID + "-postgres-2"},
	}}
	h.kube.CRDs[inst.Namespace+"/"+inst.ProjectID+"-postgres"] = cluster
	return h, inst, nats
}

func helmReleases(kube *k8s.MockClient, namespace string) []string {
	var releases []string
	for key := range kube.HelmReleases {
		if release, found := strings.CutPrefix(key, namespace+"/"); found {
			releases = append(releases, release)
		}
	}
	slices.Sort(releases)
	return releases
}

func TestResumeRedeploysBothWatchersOfASetUpClusterWithOneBusIdentity(t *testing.T) {
	h, inst, nats := clusterDocuments(t, documentDBAnswers{setUp: true})
	if err := h.svc.RestartReplication(context.Background(), inst); err != nil {
		t.Fatalf("RestartReplication: %v", err)
	}
	if got := helmReleases(h.kube, inst.Namespace); !slices.Equal(got, []string{"excalibase-watcher", documentWatcherRelease}) {
		t.Fatalf("releases %v", got)
	}
	rows := h.kube.HelmReleases[inst.Namespace+"/excalibase-watcher"]["nats"].(map[string]interface{})
	documents := h.kube.HelmReleases[inst.Namespace+"/"+documentWatcherRelease]["nats"].(map[string]interface{})
	if rows["password"] != documents["password"] || rows["password"] == "" || len(nats.hashes) != 1 {
		t.Fatal("the two watchers must share one freshly minted bus identity")
	}
	if !strings.Contains(strings.Join(h.kube.Calls, ","), "ExecInPod:"+inst.Namespace+"/"+inst.ProjectID+"-postgres-2") {
		t.Fatalf("the probe did not ask the current primary: %v", h.kube.Calls)
	}
}

func TestResumeOfAClusterNotSetUpRunsOnlyTheRowWatcher(t *testing.T) {
	h, inst, _ := clusterDocuments(t, documentDBAnswers{setUp: false})
	if err := h.svc.RestartReplication(context.Background(), inst); err != nil {
		t.Fatalf("RestartReplication: %v", err)
	}
	if got := helmReleases(h.kube, inst.Namespace); !slices.Equal(got, []string{"excalibase-watcher"}) {
		t.Fatalf("releases %v", got)
	}
}

func TestSettingUpAClusterNeedsNoRestartAndStartsTheWatcher(t *testing.T) {
	answers := documentDBAnswers{walLevel: "logical"}
	h, inst, _ := clusterDocuments(t, answers)
	h.kube.ExecAnswer = func(cmd []string) (string, error) {
		answers.setUp = ranRealtimeSQL(h.kube.ExecCommands)
		return answers.answer(cmd)
	}
	result, err := h.svc.EnableDocumentDBRealtime(context.Background(), inst.ProjectID, false)
	if err != nil || result.Restarted {
		t.Fatalf("result %+v err %v", result, err)
	}
	if got := helmReleases(h.kube, inst.Namespace); !slices.Contains(got, documentWatcherRelease) {
		t.Fatalf("releases %v", got)
	}
}

func TestSettingUpAClusterThatDoesNotDecodeLogicallyIsRefused(t *testing.T) {
	h, inst, _ := clusterDocuments(t, documentDBAnswers{walLevel: "replica"})
	if _, err := h.svc.EnableDocumentDBRealtime(context.Background(), inst.ProjectID, true); !errors.Is(err, ErrDocumentDBNotDecodingLogically) {
		t.Fatalf("err %v", err)
	}
	if ranRealtimeSQL(h.kube.ExecCommands) || len(h.kube.HelmReleases) != 0 {
		t.Fatal("a refused set-up changed the project")
	}
}

func TestSettingUpAClusterWhoseWALLevelCannotBeReadFails(t *testing.T) {
	h, inst, _ := clusterDocuments(t, documentDBAnswers{walLevel: "logical"})
	h.kube.ExecAnswer = func(cmd []string) (string, error) { return "", errors.New("exec: pod gone") }
	if _, err := h.svc.EnableDocumentDBRealtime(context.Background(), inst.ProjectID, false); err == nil || !strings.Contains(err.Error(), "wal_level") {
		t.Fatalf("err %v", err)
	}
	if len(h.kube.HelmReleases) != 0 {
		t.Fatal("a failed set-up started a watcher")
	}
}

func TestResumeOfASetUpClusterSaysWhenTheProbeFails(t *testing.T) {
	h, inst, _ := clusterDocuments(t, documentDBAnswers{setUp: true})
	h.kube.ExecAnswer = func(cmd []string) (string, error) { return "", errors.New("exec: pod gone") }
	if err := h.svc.RestartReplication(context.Background(), inst); err == nil || !strings.Contains(err.Error(), "documentdb realtime") {
		t.Fatalf("err %v", err)
	}
}

func TestSettingUpAnUnknownProjectIsRefused(t *testing.T) {
	h, _, _ := clusterDocuments(t, documentDBAnswers{walLevel: "logical"})
	if _, err := h.svc.EnableDocumentDBRealtime(context.Background(), "proj-nope", false); err == nil {
		t.Fatal("set up a project that does not exist")
	}
}

func TestASingleHostResumeWithoutTheWatcherLoginFails(t *testing.T) {
	h, _ := singleHostDocuments(t, documentDBAnswers{setUp: true}, true)
	inst := singleHostDocumentProject(t, h)
	if err := h.vault.Delete(vaultCredentialPath(inst.ProjectID, roleWatcher)); err != nil {
		t.Skip("vault cannot delete:", err)
	}
	if err := h.svc.RestartReplication(context.Background(), inst); err == nil {
		t.Fatal("resumed a document watcher with no login")
	}
}
