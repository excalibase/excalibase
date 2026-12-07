package dockerbuilds

import (
	"encoding/json"
	"testing"

	"github.com/docker/docker/api/types/container"

	"github.com/excalibase/provisioning-poc/internal/appbuilds"
	"github.com/excalibase/provisioning-poc/internal/engineproxy"
)

// EXC-677: on a single host every step is created through the engine proxy. Each step of each builder, as the
// runner lays it out, must be a create the proxy's policy admits: a refusal there is a build that never starts.
func TestEveryAppStepIsACreateTheEngineProxyAdmits(t *testing.T) {
	policy := engineproxy.Policy{ManagedLabel: labelManaged, NetworkPrefix: "excalibase-net-", VolumePrefix: "excalibase-vol-",
		ContainerPrefix: "excalibase-", Runtimes: []string{"runsc"}}
	for _, builder := range []appbuilds.Builder{appbuilds.BuilderDockerfile, appbuilds.BuilderBuildpacks} {
		engine := newFakeEngine()
		startApp(t, newTestAppRunner(t, engine, "runsc", false), builder)
		for _, name := range planFor(builder).chain {
			created := engine.get(step(name))
			if created == nil {
				t.Fatalf("%s: no %s step", builder, name)
			}
			body, err := json.Marshal(container.CreateRequest{Config: &created.config, HostConfig: &created.host})
			if err != nil {
				t.Fatal(err)
			}
			if err := policy.CheckCreate(step(name), body); err != nil {
				t.Errorf("%s step %s: %v", builder, name, err)
			}
		}
	}
}
