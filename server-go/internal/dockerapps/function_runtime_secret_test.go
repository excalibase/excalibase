package dockerapps

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/mount"

	"github.com/excalibase/provisioning-poc/internal/engineproxy"
)

const functionSecretPath = "/run/secrets/runtime-secret"

// EXC-965: the runtime's secret is in a file in a volume only that runtime mounts, read-only. It is in no
// container configuration an engine client can read: not the environment, not a label.
func TestFunctionRuntimeEnvHoldsNoSecret(t *testing.T) {
	host, engine := functionRuntime(t, nil)
	if err := host.Ensure(context.Background(), functionScope, functionSpec()); err != nil {
		t.Fatal(err)
	}
	runtime := onlyFunctionRuntime(t, engine)
	for _, env := range runtime.config.Env {
		if strings.Contains(env, "s3cret") || strings.HasPrefix(env, "RUNTIME_SECRET=") {
			t.Errorf("the container's environment holds the secret: %q", env)
		}
	}
	if !slices.Contains(runtime.config.Env, "RUNTIME_SECRET_FILE="+functionSecretPath) {
		t.Errorf("the runtime is not told where its secret file is: %v", runtime.config.Env)
	}
	for key, value := range runtime.config.Labels {
		if strings.Contains(value, "s3cret") {
			t.Errorf("label %s holds the secret", key)
		}
	}
}

func TestFunctionRuntimeMountsItsSecretVolumeReadOnlyAndNothingElse(t *testing.T) {
	host, engine := functionRuntime(t, nil)
	if err := host.Ensure(context.Background(), functionScope, functionSpec()); err != nil {
		t.Fatal(err)
	}
	runtime := onlyFunctionRuntime(t, engine)
	if len(runtime.host.Mounts) != 1 {
		t.Fatalf("mounts %+v, want exactly the secret volume", runtime.host.Mounts)
	}
	secret := runtime.host.Mounts[0]
	labels := engine.volumes[secret.Source]
	if secret.Type != mount.TypeVolume || !secret.ReadOnly || secret.Target != "/run/secrets" {
		t.Errorf("mount %+v, want a read-only volume at /run/secrets", secret)
	}
	owner := runtime.config.Labels[engineproxy.FunctionOwnerLabel]
	if owner == "" || labels[engineproxy.FunctionOwnerLabel] != owner || labels[labelManaged] != "true" {
		t.Errorf("volume labels %v, container labels %v: the volume must be managed and owned by the runtime", labels, runtime.config.Labels)
	}
	if len(runtime.host.Binds) != 0 {
		t.Errorf("binds %v", runtime.host.Binds)
	}
}

func TestFunctionRuntimeSecretIsWrittenOnceThroughAFillerThatNeverRuns(t *testing.T) {
	host, engine := functionRuntime(t, nil)
	if err := host.Ensure(context.Background(), functionScope, functionSpec()); err != nil {
		t.Fatal(err)
	}
	volume := onlyFunctionRuntime(t, engine).host.Mounts[0].Source
	if got := string(engine.volumeFiles[volume]["/run/secrets/runtime-secret"]); got != "s3cret" {
		t.Fatalf("the file holds %q", got)
	}
	if len(engine.secretFillers) != 1 {
		t.Fatalf("%d fillers were made: %v", len(engine.secretFillers), engine.calls)
	}
	filler := engine.secretFillers[0]
	labels := filler.config.Labels
	if labels[engineproxy.SharedFillLabel] != "true" || labels[engineproxy.FunctionOwnerLabel] == "" || filler.starts != 0 {
		t.Errorf("filler labels %v, started %d times", labels, filler.starts)
	}
	if got := filler.host.Mounts; len(got) != 1 || got[0].ReadOnly || got[0].Source != volume || filler.host.NetworkMode != "none" {
		t.Errorf("filler mounts %+v, network %q", got, filler.host.NetworkMode)
	}
	if _, left := engine.containers[filler.id]; left {
		t.Error("the filler is left behind")
	}
	if file := engine.copiedMeta[volume]; file.mode != 0o400 || file.uid != 1000 {
		t.Errorf("the file is mode %o owned by %d, want 0400 owned by the runtime's user", file.mode, file.uid)
	}
}

func TestFunctionRuntimeSecretVolumeFollowsTheRuntimeAndGoesWithIt(t *testing.T) {
	host, engine := functionRuntime(t, nil)
	ctx := context.Background()
	if err := host.Ensure(ctx, functionScope, functionSpec()); err != nil {
		t.Fatal(err)
	}
	first := onlyFunctionRuntime(t, engine).host.Mounts[0].Source
	rotated := functionSpec()
	rotated.RuntimeSecret = "rotated"
	if err := host.Ensure(ctx, functionScope, rotated); err != nil {
		t.Fatal(err)
	}
	if got := string(engine.volumeFiles[first]["/run/secrets/runtime-secret"]); got != "rotated" {
		t.Fatalf("after a rotation the file holds %q", got)
	}
	if secrets := secretVolumes(engine); len(secrets) != 1 {
		t.Fatalf("%d secret volumes after a rotation, want 1: %v", len(secrets), secrets)
	}
	if err := host.remove(ctx, functionScope); err != nil {
		t.Fatal(err)
	}
	if secrets := secretVolumes(engine); len(secrets) != 0 {
		t.Fatalf("the secret volume outlives its project: %v", secrets)
	}
}

func secretVolumes(engine *fakeEngine) []string {
	var out []string
	for name, labels := range engine.volumes {
		if labels[engineproxy.FunctionOwnerLabel] != "" {
			out = append(out, name)
		}
	}
	return out
}

func TestFunctionRuntimeIsNotMadeWhenItsSecretCannotBeWritten(t *testing.T) {
	host, engine := functionRuntime(t, nil)
	engine.failCopy = true
	if err := host.Ensure(context.Background(), functionScope, functionSpec()); err == nil {
		t.Fatal("a runtime was made with no secret file")
	}
	if len(engine.functionRuntimes()) != 0 || len(secretVolumes(engine)) != 0 {
		t.Errorf("runtimes %d, volumes %v: nothing must be left", len(engine.functionRuntimes()), secretVolumes(engine))
	}
}
