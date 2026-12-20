package provisioner

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const documentDBContainer = "excalibase-p1-postgres"

// A plan of 4Gi: a small plan is restarted once more at creation for its max_connections (bug 56), which these tests about realtime do not count.
var realtimeTier = config.TierConfig{Memory: "4Gi", CPU: "0.5", StorageSize: "10Gi"}

// answerWALLevel makes SHOW wal_level answer level until a restart, then logical.
func answerWALLevel(engine *fakeEngine, level string) {
	engine.stdinAnswer = func(_ string, _ []string, stdin string) (string, error) {
		if strings.Contains(stdin, "SHOW wal_level") {
			if slices.ContainsFunc(engine.calls, func(call string) bool { return strings.HasPrefix(call, "stop:"+documentDBContainer) }) {
				return "logical\n", nil
			}
			return level + "\n", nil
		}
		return "", nil
	}
}

func provisionRealtimeDocumentDB(t *testing.T, engine *fakeEngine, realtime bool) {
	t.Helper()
	p := NewDockerPostgreSQLProvisioner(engine)
	p.SetDocumentDBRealtime(realtime)
	if _, err := p.Provision(context.Background(), dockerDocumentDBRequest(), realtimeTier, noStages); err != nil {
		t.Fatalf("Provision: %v (calls %v)", err, engine.calls)
	}
}

func noStages(domain.ProvisioningStage) {}

func stdinWith(engine *fakeEngine, fragment string) (int, string) {
	for i, stdin := range engine.stdin {
		if strings.Contains(stdin, fragment) {
			return i, stdin
		}
	}
	return -1, ""
}

func TestNewDocumentDBProjectWithRealtimeDecodesLogicallyBeforeTheGatewayStarts(t *testing.T) {
	engine := newFakeEngine()
	answerWALLevel(engine, "replica")
	provisionRealtimeDocumentDB(t, engine, true)

	_, settings := stdinWith(engine, "ALTER SYSTEM SET wal_level")
	for _, want := range []string{"ALTER SYSTEM SET wal_level = 'logical'", "ALTER SYSTEM SET max_replication_slots = '32'",
		"ALTER SYSTEM SET max_slot_wal_keep_size = '2048MB'"} {
		if !strings.Contains(settings, want) {
			t.Errorf("settings script lacks %q: %q", want, settings)
		}
	}
	stop := engine.indexOf("stop:" + documentDBContainer)
	gateway := engine.indexOf("create:" + DocumentDBGatewayName("p1"))
	if stop < 0 || gateway < 0 || stop > gateway {
		t.Fatalf("postgres was not restarted for logical decoding before the gateway started: %v", engine.calls)
	}
}

func TestNewDocumentDBProjectWithRealtimeBootstrapsTheSharedSQL(t *testing.T) {
	engine := newFakeEngine()
	answerWALLevel(engine, "logical")
	provisionRealtimeDocumentDB(t, engine, true)
	_, bootstrap := stdinWith(engine, config.DocumentDBBootstrapSQL()[0])
	for _, statement := range config.DocumentDBRealtimeSQL() {
		if !strings.Contains(bootstrap, statement+";\n") {
			t.Fatalf("bootstrap lacks realtime statement %q", statement)
		}
	}
	if engine.indexOf("stop:"+documentDBContainer) >= 0 {
		t.Fatalf("a server already decoding logically was restarted: %v", engine.calls)
	}
}

func TestNewDocumentDBProjectWithoutRealtimeIsUnchanged(t *testing.T) {
	engine := newFakeEngine()
	answerWALLevel(engine, "replica")
	provisionRealtimeDocumentDB(t, engine, false)
	if i, _ := stdinWith(engine, "wal_level"); i >= 0 {
		t.Fatalf("realtime off still touched wal_level: %q", engine.stdin[i])
	}
	if i, _ := stdinWith(engine, config.DocumentDBWatcherPublication); i >= 0 {
		t.Fatalf("realtime off still ran the realtime SQL: %q", engine.stdin[i])
	}
	if engine.indexOf("stop:"+documentDBContainer) >= 0 {
		t.Fatalf("realtime off restarted postgres: %v", engine.calls)
	}
}

func TestExistingDocumentDBProjectRefusesARestartItWasNotAllowed(t *testing.T) {
	engine := newFakeEngine()
	provisionRealtimeDocumentDB(t, engine, false)
	answerWALLevel(engine, "replica")
	engine.calls, engine.stdin = nil, nil

	p := NewDockerPostgreSQLProvisioner(engine)
	restarted, err := p.EnableDocumentDBRealtime(context.Background(), "p1", documentDBContainer, "1024MB", false)
	if !errors.Is(err, ErrDocumentDBRealtimeNeedsRestart) || restarted {
		t.Fatalf("restarted %v err %v, want a refusal naming the restart", restarted, err)
	}
	if i, _ := stdinWith(engine, "ALTER SYSTEM"); i >= 0 || engine.indexOf("stop:") >= 0 {
		t.Fatalf("a refused step changed the server: %v %q", engine.calls, engine.stdin)
	}
}

func TestExistingDocumentDBProjectRestartsOnceAndBringsItsGatewayBack(t *testing.T) {
	engine := newFakeEngine()
	provisionRealtimeDocumentDB(t, engine, false)
	answerWALLevel(engine, "replica")
	engine.calls, engine.stdin = nil, nil

	p := NewDockerPostgreSQLProvisioner(engine)
	restarted, err := p.EnableDocumentDBRealtime(context.Background(), "p1", documentDBContainer, "1024MB", true)
	if err != nil || !restarted {
		t.Fatalf("restarted %v err %v", restarted, err)
	}
	stopDatabase := engine.indexOf("stop:" + documentDBContainer)
	stopGateway := engine.indexOf("stop:" + DocumentDBGatewayName("p1"))
	if stopDatabase < 0 || stopGateway < stopDatabase {
		t.Fatalf("the gateway was not restarted into the new namespace: %v", engine.calls)
	}
}

func TestExistingDocumentDBProjectAlreadyDecodingIsNotRestarted(t *testing.T) {
	engine := newFakeEngine()
	provisionRealtimeDocumentDB(t, engine, false)
	answerWALLevel(engine, "logical")
	engine.calls, engine.stdin = nil, nil

	p := NewDockerPostgreSQLProvisioner(engine)
	restarted, err := p.EnableDocumentDBRealtime(context.Background(), "p1", documentDBContainer, "1024MB", false)
	if err != nil || restarted {
		t.Fatalf("restarted %v err %v", restarted, err)
	}
	if _, settings := stdinWith(engine, "max_slot_wal_keep_size"); !strings.Contains(settings, "pg_reload_conf()") {
		t.Fatalf("the WAL cap was not written and reloaded: %q", engine.stdin)
	}
	if engine.indexOf("stop:") >= 0 {
		t.Fatalf("restarted anyway: %v", engine.calls)
	}
}

// One SQL file, two callers: Kubernetes' initdb and a single host's bootstrap
// run the same statements, in the same order.
func TestDocumentDBRealtimeSQLIsTheSameOnKubernetesAndASingleHost(t *testing.T) {
	cluster := k8s.BuildPostgreSQLCluster(k8s.PostgreSQLClusterOpts{
		Infra: domain.NewInfraNames("p1"), ProjectID: "p1", Namespace: "ns", DocumentDB: true, DocumentDBRealtime: true,
		Tier: config.TierConfig{Memory: "1Gi", CPU: "1", Instances: 1, StorageSize: "10Gi"},
	})
	raw, _, _ := unstructured.NestedSlice(cluster.Object, "spec", "bootstrap", "initdb", "postInitSQL")
	kubernetes := make([]string, 0, len(raw))
	for _, statement := range raw {
		kubernetes = append(kubernetes, statement.(string))
	}
	singleHost := strings.Join(kubernetes, ";\n") + ";\n"
	if got := documentDBBootstrapScript(true); got != singleHost {
		t.Fatalf("a single host bootstraps\n%s\nKubernetes runs\n%s", got, singleHost)
	}
	for _, statement := range config.DocumentDBRealtimeSQL() {
		if !slices.Contains(kubernetes, statement) {
			t.Fatalf("Kubernetes lacks %q", statement)
		}
	}
}

// Each step that fails stops the set-up and says which step it was.
func TestASingleHostRealtimeStepThatFailsIsNamed(t *testing.T) {
	cases := map[string]struct {
		failOn string
		answer func(string) (string, error)
		want   string
	}{
		"reading wal_level": {answer: func(stdin string) (string, error) {
			return "", errors.New("psql: boom")
		}, want: "read wal_level"},
		"writing the settings": {answer: func(stdin string) (string, error) {
			if strings.Contains(stdin, "ALTER SYSTEM") {
				return "", errors.New("psql: boom")
			}
			return "replica\n", nil
		}, want: "write the realtime settings"},
		"stopping":          {failOn: "stop:" + documentDBContainer, want: "stop to decode logically"},
		"starting":          {failOn: "start:" + documentDBContainer, want: "start to decode logically"},
		"the gateway after": {failOn: "stop:" + DocumentDBGatewayName("p1"), want: "restart the gateway"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			engine := newFakeEngine()
			provisionRealtimeDocumentDB(t, engine, false)
			answerWALLevel(engine, "replica")
			if tc.answer != nil {
				engine.stdinAnswer = func(_ string, _ []string, stdin string) (string, error) { return tc.answer(stdin) }
			}
			engine.failOn = tc.failOn
			_, err := NewDockerPostgreSQLProvisioner(engine).EnableDocumentDBRealtime(context.Background(), "p1", documentDBContainer, "", true)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
		})
	}
}

func TestASingleHostWithoutADiskSizeKeepsPostgresWALLimit(t *testing.T) {
	if got := slotWALCap(config.TierConfig{}); got != "" {
		t.Fatalf("cap %q", got)
	}
	if strings.Contains(documentDBRealtimeSettingsSQL(""), "max_slot_wal_keep_size") {
		t.Fatal("a cap was written without a disk size")
	}
}
