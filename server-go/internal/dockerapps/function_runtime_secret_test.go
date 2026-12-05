package dockerapps

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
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

// A runtime made when the secret was in its environment is moved to the file by the next change to it,
// not destroyed by it.
func legacyRuntime(t *testing.T) (*FunctionRuntime, *fakeEngine, *fakeContainer) {
	t.Helper()
	host, engine := functionRuntime(t, withLimiter)
	if err := host.Ensure(context.Background(), functionScope, cappedSpec(functionCap)); err != nil {
		t.Fatal(err)
	}
	runtime := onlyFunctionRuntime(t, engine)
	for _, name := range secretVolumes(engine) {
		delete(engine.volumes, name)
	}
	delete(runtime.config.Labels, engineproxy.FunctionOwnerLabel)
	runtime.host.Mounts = nil
	runtime.config.Env = []string{"RUNTIME_SECRET=s3cret", "RUNTIME_SECRET_FROM_ENV=1", "ALLOWED_HOSTS=api.example.com:443"}
	return host, engine, runtime
}

func TestApplyCapMovesARuntimeMadeWithTheSecretInItsEnvironmentToTheFile(t *testing.T) {
	host, engine, _ := legacyRuntime(t)
	if changed, err := host.ApplyCap(context.Background(), functionScope, 2*functionCap); err != nil || !changed {
		t.Fatalf("changed = %v, %v", changed, err)
	}
	after := onlyFunctionRuntime(t, engine)
	if len(after.host.Mounts) != 1 || !after.host.Mounts[0].ReadOnly || after.config.Labels[engineproxy.FunctionOwnerLabel] == "" {
		t.Fatalf("the replacement has no secret volume: mounts %+v, labels %v", after.host.Mounts, after.config.Labels)
	}
	for _, env := range after.config.Env {
		if strings.HasPrefix(env, "RUNTIME_SECRET=") || strings.HasPrefix(env, "RUNTIME_SECRET_FROM_ENV=") {
			t.Errorf("the secret is still in the environment: %q", env)
		}
	}
	if !slices.Contains(after.config.Env, "RUNTIME_SECRET_FILE="+functionSecretPath) || !slices.Contains(after.config.Env, "ALLOWED_HOSTS=api.example.com:443") {
		t.Errorf("env %v", after.config.Env)
	}
	if got := string(engine.volumeFiles[after.host.Mounts[0].Source][functionSecretPath]); got != "s3cret" {
		t.Errorf("the file holds %q", got)
	}
}

func TestApplyCapLeavesALegacyRuntimeThatCarriesNoSecretAlone(t *testing.T) {
	host, engine, runtime := legacyRuntime(t)
	runtime.config.Env = []string{"ALLOWED_HOSTS=api.example.com:443"}
	if _, err := host.ApplyCap(context.Background(), functionScope, 2*functionCap); err == nil {
		t.Fatal("a runtime with no secret to move was replaced")
	}
	if onlyFunctionRuntime(t, engine).id != runtime.id {
		t.Error("the old runtime was removed before the move could happen")
	}
}

func TestResumeMovesALegacyStoppedRuntimeToTheFile(t *testing.T) {
	host, engine, _ := legacyRuntime(t)
	ctx := context.Background()
	if err := host.stop(ctx, functionScope); err != nil {
		t.Fatal(err)
	}
	if _, err := host.ApplyCap(ctx, functionScope, 2*functionCap); err != nil {
		t.Fatal(err)
	}
	if err := host.start(ctx, functionScope); err != nil {
		t.Fatal(err)
	}
	if after := onlyFunctionRuntime(t, engine); after.state == "running" && len(after.host.Mounts) == 1 {
		return
	}
	t.Fatalf("a resumed legacy runtime did not get its secret volume: %+v", onlyFunctionRuntime(t, engine).host.Mounts)
}

// The runtimes made when the secret was in the environment are replaced by the next Ensure.
func TestFunctionConfigHashChangedWhenTheSecretMovedToAFile(t *testing.T) {
	spec := functionSpec()
	old := sha256.Sum256([]byte(fmt.Sprint(spec.Image, "|", spec.RuntimeSecret, "|", spec.Tier, "|", spec.ProvisioningURL, "|",
		edgefn.EgressEnvValue(edgefn.MergeEgressHosts(spec.AllowedHosts, spec.PlatformHosts)))))
	if functionConfigHash(spec) == hex.EncodeToString(old[:8]) {
		t.Fatal("a runtime that holds the secret in its environment would count as up to date")
	}
}

// A filler a crash left holds the volume; the next start and the deletion must not be stuck behind it.
func TestALeftoverFillerDoesNotBlockTheSecretVolume(t *testing.T) {
	host, engine := functionRuntime(t, nil)
	ctx := context.Background()
	if err := host.Ensure(ctx, functionScope, functionSpec()); err != nil {
		t.Fatal(err)
	}
	volume := onlyFunctionRuntime(t, engine).host.Mounts[0].Source
	engine.containers["left"] = &fakeContainer{id: "left", name: volume + "-fill", state: "created",
		host: container.HostConfig{Mounts: []mount.Mount{{Type: mount.TypeVolume, Source: volume, Target: "/run/secrets"}}}}
	engine.volumeFiles[volume]["/run/secrets/old"] = []byte("stale")
	rotated := functionSpec()
	rotated.RuntimeSecret = "rotated"
	if err := host.Ensure(ctx, functionScope, rotated); err != nil {
		t.Fatalf("a leftover filler blocks the next Ensure: %v", err)
	}
	if _, stale := engine.volumeFiles[volume]["/run/secrets/old"]; stale {
		t.Error("the rotated volume still holds what the last one had")
	}
	engine.containers["left"] = &fakeContainer{id: "left", name: volume + "-fill", state: "created",
		host: container.HostConfig{Mounts: []mount.Mount{{Type: mount.TypeVolume, Source: volume, Target: "/run/secrets"}}}}
	if err := host.remove(ctx, functionScope); err != nil || len(secretVolumes(engine)) != 0 {
		t.Fatalf("a leftover filler blocks the deletion: %v, volumes %v", err, secretVolumes(engine))
	}
}

func TestSecretVolumeGoesWhenTheRuntimeCannotBeCreated(t *testing.T) {
	host, engine := functionRuntime(t, nil)
	engine.failCreateFor = "excalibase-fn-"
	if err := host.Ensure(context.Background(), functionScope, functionSpec()); err == nil {
		t.Fatal("expected the create to fail")
	}
	if secrets := secretVolumes(engine); len(secrets) != 0 {
		t.Errorf("a secret volume with no runtime is left: %v", secrets)
	}
}

func TestFunctionRuntimeNeedsTheToolsImageToWriteItsSecret(t *testing.T) {
	host, engine := functionRuntime(t, nil)
	host.apps.opts.ToolsImage = ""
	err := host.Ensure(context.Background(), functionScope, functionSpec())
	if err == nil || !strings.Contains(err.Error(), "APP_DISK_TOOLS_IMAGE") || len(engine.functionRuntimes()) != 0 {
		t.Fatalf("err %v, runtimes %d", err, len(engine.functionRuntimes()))
	}
}
