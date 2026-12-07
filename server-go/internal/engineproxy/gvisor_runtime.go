package engineproxy

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"path"
	"sync"
)

// gvisorCheck is what the proxy has learned of the engine's "runsc": read once, on the first create that needs it,
// and kept. A read that failed is not kept: the next create asks again.
type gvisorCheck struct {
	mu     sync.Mutex
	known  bool
	isReal bool
}

// requireGVisorForUnconfinedSeccomp refuses a create that drops the engine's seccomp profile unless the engine's
// runtime named "runsc" is the runsc binary: a daemon.json can map that name to runc, and the profile is the only
// sandbox left then. Fail closed: an engine that cannot be asked, or does not answer as expected, is refused.
func (h *Handler) requireGVisorForUnconfinedSeccomp(ctx context.Context, body []byte) error {
	var create struct {
		HostConfig struct{ SecurityOpt []string }
	}
	if err := json.Unmarshal(body, &create); err != nil || !asksForUnconfinedSeccomp(create.HostConfig.SecurityOpt) {
		return nil
	}
	isGVisor, err := h.engineRunsGVisor(ctx)
	if err != nil {
		return refuse("HostConfig.SecurityOpt %s needs the engine's runtime %q to be gVisor, and the engine could not be asked: %v", unconfinedSeccomp, gvisorRuntime, err)
	}
	if !isGVisor {
		return refuse("HostConfig.SecurityOpt %s needs the engine's runtime %q to be the runsc binary", unconfinedSeccomp, gvisorRuntime)
	}
	return nil
}

func (h *Handler) engineRunsGVisor(ctx context.Context) (bool, error) {
	check := &h.gvisor
	check.mu.Lock()
	defer check.mu.Unlock()
	if check.known {
		return check.isReal, nil
	}
	var info struct {
		Runtimes map[string]struct{ Path string }
	}
	if err := h.inspect(ctx, infoPath, &info); err != nil {
		return false, fmt.Errorf("reading the engine's info: %w", err)
	}
	runtime, listed := info.Runtimes[gvisorRuntime]
	check.known, check.isReal = true, listed && path.Base(runtime.Path) == gvisorRuntime
	if !check.isReal {
		log.Printf("engine proxy: the engine's runtime %q runs %q, not the %s binary: no container may drop its seccomp profile", gvisorRuntime, runtime.Path, gvisorRuntime)
	}
	return check.isReal, nil
}
