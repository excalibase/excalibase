package engineproxy

import (
	"bytes"
	"log"
	"net/http"
	"strings"
	"sync"
	"testing"
)

const buildKitName = "excalibase-build-b1-buildkit"

func buildKitCreate(t *testing.T) string {
	t.Helper()
	return string(createWithSeccomp(t, []any{unconfinedSeccomp}, nil))
}

func createStatus(t *testing.T, base, name, body string) int {
	t.Helper()
	resp := call(t, base, http.MethodPost, "/v1.47/containers/create?name="+name, body)
	defer resp.Body.Close()
	return resp.StatusCode
}

func infoCalls(engine *fakeEngine) int {
	engine.mu.Lock()
	defer engine.mu.Unlock()
	count := 0
	for _, c := range engine.forwarded {
		if strings.HasSuffix(c, " /info") {
			count++
		}
	}
	return count
}

// EXC-677: the proxy trusts the runtime's name only so far: a daemon.json that maps "runsc" to runc would give an
// unconfined BuildKit step no sandbox at all. It asks the engine which binary "runsc" is.
func TestUnconfinedSeccompIsAdmittedWhenTheEngineRunsRunscAsGVisor(t *testing.T) {
	engine, proxy := newProxy(t)
	engine.runtimes = map[string]string{"runc": "runc", "runsc": "/usr/local/bin/runsc"}
	if got := createStatus(t, proxy.URL, buildKitName, buildKitCreate(t)); got != http.StatusOK {
		t.Fatalf("a BuildKit step under a real runsc = %d, want 200", got)
	}
}

func TestUnconfinedSeccompIsRefusedWhenTheEngineMapsRunscToAnotherBinary(t *testing.T) {
	for name, runtimes := range map[string]map[string]string{
		"runsc mapped to runc":        {"runsc": "/usr/bin/runc"},
		"a path that only ends so":    {"runsc": "/usr/bin/not-runsc"},
		"a path of runsc's directory": {"runsc": "/opt/runsc/runc"},
		"an empty path":               {"runsc": ""},
		"no runsc at all":             {"runc": "runc"},
		"no runtimes listed":          nil,
	} {
		engine, proxy := newProxy(t)
		engine.runtimes = runtimes
		if got := createStatus(t, proxy.URL, buildKitName, buildKitCreate(t)); got != http.StatusForbidden {
			t.Errorf("%s = %d, want 403", name, got)
		}
		if engine.reached("POST /v1.47/containers/create") {
			t.Errorf("%s: the create reached the engine", name)
		}
	}
}

func TestUnconfinedSeccompIsRefusedWhenTheEngineCannotBeAsked(t *testing.T) {
	engine, proxy := newProxy(t)
	engine.runtimes = map[string]string{"runsc": "/usr/local/bin/runsc"}
	engine.failInfo = true
	if got := createStatus(t, proxy.URL, buildKitName, buildKitCreate(t)); got == http.StatusOK {
		t.Fatal("a BuildKit step was admitted while the engine's /info failed")
	}
	// A failed read is not remembered: the engine answers again, and the step is admitted.
	engine.failInfo = false
	if got := createStatus(t, proxy.URL, buildKitName, buildKitCreate(t)); got != http.StatusOK {
		t.Fatalf("after the engine answered = %d, want 200", got)
	}
}

func TestTheEnginesRuntimesAreReadOnceAndAnotherBinaryIsLoggedOnce(t *testing.T) {
	engine, proxy := newProxy(t)
	engine.runtimes = map[string]string{"runsc": "/usr/bin/runc"}
	var logged bytes.Buffer
	var mu sync.Mutex
	previous := log.Writer()
	log.SetOutput(writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return logged.Write(p) }))
	t.Cleanup(func() { log.SetOutput(previous) })
	for range 3 {
		createStatus(t, proxy.URL, buildKitName, buildKitCreate(t))
	}
	if got := infoCalls(engine); got != 1 {
		t.Errorf("the engine was asked %d times, want once", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if got := strings.Count(logged.String(), "not the runsc binary: no container may drop"); got != 1 {
		t.Errorf("the refusal was logged %d times, want once:\n%s", got, logged.String())
	}
}

func TestACreateWithoutUnconfinedSeccompNeverAsksTheEngine(t *testing.T) {
	engine, proxy := newProxy(t)
	if got := createStatus(t, proxy.URL, "excalibase-p1-postgres", string(createBody(t, nil))); got != http.StatusOK {
		t.Fatalf("create = %d", got)
	}
	if got := infoCalls(engine); got != 0 {
		t.Errorf("a create with its engine profile asked /info %d times", got)
	}
}

func TestANonBuildKitStepWithUnconfinedSeccompIsRefusedEvenUnderRealGVisor(t *testing.T) {
	engine, proxy := newProxy(t)
	engine.runtimes = map[string]string{"runsc": "/usr/local/bin/runsc"}
	if got := createStatus(t, proxy.URL, "excalibase-build-b1-prepare", buildKitCreate(t)); got != http.StatusForbidden {
		t.Fatalf("a prepare step with seccomp=unconfined = %d, want 403", got)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
