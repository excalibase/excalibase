package dockerapps

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// engineWithoutRoom refuses to create the containers that refuse picks, as an engine with a full disk does.
type engineWithoutRoom struct {
	Engine
	refuse func(name string) bool
}

func (e *engineWithoutRoom) ContainerCreate(ctx context.Context, config *container.Config, host *container.HostConfig, nets *network.NetworkingConfig, platform *ocispec.Platform, name string) (container.CreateResponse, error) {
	if e.refuse(name) {
		return container.CreateResponse{}, errors.New("no space left on device")
	}
	return e.Engine.ContainerCreate(ctx, config, host, nets, platform, name)
}

// A changed limit replaces every single host's runtime once (EXC-1318). When the new one cannot be made, the ensure
// says so, and the next ensure with room brings the runtime back.
func TestFunctionRuntimeWhoseReplacementFailsHalfwayComesBackAtTheNextEnsure(t *testing.T) {
	runtime := functionContainerName(functionScope)
	for step, refuse := range map[string]func(string) bool{
		"the secret's volume": func(name string) bool { return name != runtime },
		"the runtime itself":  func(name string) bool { return name == runtime },
	} {
		t.Run(step, func(t *testing.T) {
			host, engine := functionRuntime(t, nil)
			ctx := context.Background()
			if err := host.Ensure(ctx, functionScope, functionSpec()); err != nil {
				t.Fatal(err)
			}
			engine.created[0].config.Labels[labelFunctionConfig] = "an older release's"
			kept := host.engine
			host.engine = &engineWithoutRoom{Engine: kept, refuse: refuse}
			if err := host.Ensure(ctx, functionScope, functionSpec()); err == nil || !strings.Contains(err.Error(), "no space left") {
				t.Fatalf("err = %v, want the engine's refusal", err)
			}
			host.engine = kept
			if err := host.Ensure(ctx, functionScope, functionSpec()); err != nil {
				t.Fatalf("ensure with room again: %v", err)
			}
			if state, err := host.Rollout(ctx, functionScope); err != nil || state != k8s.DenoRuntimeReady {
				t.Fatalf("rollout = %v, %v, want a ready runtime", state, err)
			}
		})
	}
}
