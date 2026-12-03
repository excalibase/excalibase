package main

import (
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/dockerapps"
	"github.com/go-chi/chi/v5"
)

type noAttention struct{ adminconsole.AttentionReader }

func runtimeMounting(t *testing.T, diskNoexec bool) *dockerapps.Runtime {
	t.Helper()
	runtime, err := dockerapps.New(struct{ dockerapps.Engine }{}, dockerapps.Options{
		NetworkPrefix: "excalibase-net-", VolumePrefix: "excalibase-vol-",
		EdgeContainer: "excalibase-edge", EdgeTLSAddress: "excalibase-edge:443", RoutesDir: t.TempDir(),
		ProbeBinary: []byte("probe"), ToolsImage: "tools:1", Route: apphost.Route{Domain: "apps.example.com"},
		Projects: scopeLookup{}, DiskNoexec: diskNoexec,
	})
	if err != nil {
		t.Fatal(err)
	}
	return runtime
}

type scopeLookup struct{ dockerapps.ProjectScopes }

func TestExecDiskSourceIsAbsentWithoutARuntimeThatMountsNoexec(t *testing.T) {
	if execDiskSource(nil) != nil {
		t.Error("a source was made with no runtime")
	}
}

func TestSingleHostAppOptionsMountDisksNoexecOnPodmanOnly(t *testing.T) {
	for _, podman := range []bool{true, false} {
		opts := singleHostAppOptions(config.AppConfig{}, []byte("probe"), podman, nil)
		if opts.DiskNoexec != podman || opts.TmpCopyUp != podman {
			t.Errorf("podman=%v: DiskNoexec=%v TmpCopyUp=%v", podman, opts.DiskNoexec, opts.TmpCopyUp)
		}
	}
}

// Where disks are not mounted noexec the list would always read empty, which looks like a finished rollout.
func TestExecDiskRouteIsMountedOnlyWhereTheRuntimeMountsNoexec(t *testing.T) {
	for _, noexec := range []bool{true, false} {
		runtime := runtimeMounting(t, noexec)
		if got := execDiskSource(runtime) != nil; got != noexec {
			t.Errorf("DiskNoexec=%v: source present = %v", noexec, got)
		}
		router := chi.NewRouter()
		router.Route("/api/admin/attention", attentionHandler(noAttention{}, runtime).Routes)
		mounted := false
		err := chi.Walk(router, func(_ string, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
			mounted = mounted || route == "/api/admin/attention/exec-disks"
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if mounted != noexec {
			t.Errorf("DiskNoexec=%v: route mounted = %v", noexec, mounted)
		}
	}
}
