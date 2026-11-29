package engineproxy

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

// EXC-899: the one narrow exception that gives a container NET_ADMIN, for the
// helper that caps an app's outbound bandwidth from inside the app's network
// namespace. Nothing else may have it.

const limiterImage = "excalibase/egress-limiter:1@sha256:5d4a1d0b2f3f0f3c1a8e0b6f5d0d2a9d7b3c1e4f6a8b0c2d4e6f8a0b1c3d5e7f"

func limiterPolicy() Policy {
	policy := joinPolicy()
	policy.LimiterImages = []string{limiterImage}
	return policy
}

const appContainerName = "excalibase-app-0123456789ab-01234567-0"

// limiterBody is what the runtime sends: the limiter image in an app's network
// namespace, NET_ADMIN and nothing else, no ports, no networks.
func limiterBody(t *testing.T, mutate func(body map[string]any)) []byte {
	t.Helper()
	return createBody(t, func(body map[string]any) {
		body["Image"] = limiterImage
		body["Labels"] = map[string]any{"excalibase.managed": "true", "excalibase.component": "egress-limiter"}
		host := hostConfig(body)
		host["NetworkMode"] = "container:" + appContainerName
		host["PortBindings"] = nil
		host["CapDrop"] = []any{"ALL"}
		host["CapAdd"] = []any{"NET_ADMIN"}
		host["SecurityOpt"] = []any{"no-new-privileges"}
		host["ReadonlyRootfs"] = true
		body["NetworkingConfig"] = map[string]any{"EndpointsConfig": nil}
		if mutate != nil {
			mutate(body)
		}
	})
}

func TestTheLimiterImageMayHoldNetAdminInAnAppsNamespace(t *testing.T) {
	if err := limiterPolicy().CheckCreate("excalibase-limit-0123456789ab", limiterBody(t, nil)); err != nil {
		t.Fatalf("limiter create refused: %v", err)
	}
}

func TestNetAdminIsRefusedToEveryoneElse(t *testing.T) {
	cases := map[string]struct {
		policy Policy
		body   []byte
	}{
		"an ordinary tenant container": {limiterPolicy(), createBody(t, setHost("CapAdd", []any{"NET_ADMIN"}))},
		"an app": {limiterPolicy(), createBody(t, func(b map[string]any) {
			hostConfig(b)["CapAdd"] = []any{"NET_ADMIN"}
			hostConfig(b)["CapDrop"] = []any{"ALL"}
		})},
		"the DocumentDB gateway":   {limiterPolicy(), gatewayBody(t, setHost("CapAdd", []any{"NET_ADMIN"}))},
		"another image, same join": {limiterPolicy(), limiterBody(t, func(b map[string]any) { b["Image"] = otherImage })},
		"the limiter image's tag instead of its digest": {limiterPolicy(), limiterBody(t, func(b map[string]any) {
			b["Image"] = strings.Split(limiterImage, "@")[0]
		})},
		"no limiter image configured": {joinPolicy(), limiterBody(t, nil)},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if err := tc.policy.CheckCreate("excalibase-limit-0123456789ab", tc.body); !errors.Is(err, ErrRefused) {
				t.Fatalf("err = %v, want refused", err)
			}
		})
	}
}

func TestTheLimiterImageGetsNothingBeyondNetAdmin(t *testing.T) {
	cases := map[string]func(map[string]any){
		"another capability":       setHost("CapAdd", []any{"NET_ADMIN", "SYS_ADMIN"}),
		"net raw as well":          setHost("CapAdd", []any{"NET_ADMIN", "NET_RAW"}),
		"a lowercase spelling":     setHost("CapAdd", []any{"net_admin", "sys_admin"}),
		"a bare string":            setHost("CapAdd", "NET_ADMIN"),
		"privileged":               setHost("Privileged", true),
		"the host's network":       setMode("host"),
		"no network namespace":     setMode("none"),
		"a project network":        setMode("excalibase-proj-p1"),
		"capabilities not dropped": setHost("CapDrop", nil),
		"only some dropped":        setHost("CapDrop", []any{"NET_RAW"}),
		"no new privileges unset":  setHost("SecurityOpt", nil),
		"a published port":         setHost("PortBindings", map[string]any{"80/tcp": []any{map[string]any{"HostIp": "127.0.0.1", "HostPort": ""}}}),
		"a host path":              setHost("Binds", []any{"/:/host"}),
		"the pid namespace":        setHost("PidMode", "host"),
		"another sandbox runtime":  setHost("Runtime", "runsc"),
		"a network of its own": func(b map[string]any) {
			b["NetworkingConfig"] = map[string]any{"EndpointsConfig": map[string]any{"excalibase-tenants": map[string]any{}}}
		},
		"unmanaged": func(b map[string]any) { b["Labels"] = map[string]any{} },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			if err := limiterPolicy().CheckCreate("excalibase-limit-0123456789ab", limiterBody(t, mutate)); !errors.Is(err, ErrRefused) {
				t.Fatalf("err = %v, want refused", err)
			}
		})
	}
}

func TestTheLimiterImageWithoutNetAdminIsStillHeldToTheNetnsRules(t *testing.T) {
	// The exception is the capability, not the image's other rights.
	body := limiterBody(t, func(b map[string]any) { hostConfig(b)["CapAdd"] = nil })
	if err := limiterPolicy().CheckCreate("excalibase-limit-0123456789ab", body); err != nil {
		t.Fatalf("a limiter that asks for less than its exception is no problem: %v", err)
	}
}

func TestTheNetnsJoinImageStaysUnableToHoldNetAdmin(t *testing.T) {
	policy := limiterPolicy()
	for _, spelling := range []string{"NET_ADMIN", "CAP_NET_ADMIN", "net_admin"} {
		body := gatewayBody(t, setHost("CapAdd", []any{spelling}))
		if err := policy.CheckCreate("excalibase-p1-documentdb", body); !errors.Is(err, ErrRefused) {
			t.Errorf("%s on the gateway: %v", spelling, err)
		}
	}
}

func newLimiterProxy(t *testing.T) (*fakeEngine, string) {
	t.Helper()
	engine, proxy := newJoinProxyWith(t, limiterPolicy(), map[string]map[string]string{
		appContainerName:          {"excalibase.managed": "true", "excalibase.component": "app"},
		"excalibase-p1-postgres":  {"excalibase.managed": "true", "excalibase.component": ""},
		"excalibase-provisioning": {"com.docker.compose.service": "provisioning"},
	})
	return engine, proxy.URL
}

func TestHandlerForwardsALimiterJoiningAnApp(t *testing.T) {
	engine, url := newLimiterProxy(t)
	resp := call(t, url, http.MethodPost, "/v1.43/containers/create?name=excalibase-limit-0123456789ab", string(limiterBody(t, nil)))
	if resp.StatusCode != http.StatusOK || !engine.reached("POST /v1.43/containers/create") {
		t.Fatalf("status %d, forwarded %v", resp.StatusCode, engine.forwarded)
	}
}

func TestHandlerRefusesALimiterJoiningAnythingButAnApp(t *testing.T) {
	for name, target := range map[string]string{
		"a project's database":  "excalibase-p1-postgres",
		"a platform container":  "excalibase-provisioning",
		"a container not there": "excalibase-p9-postgres",
	} {
		t.Run(name, func(t *testing.T) {
			engine, url := newLimiterProxy(t)
			body := limiterBody(t, setMode("container:"+target))
			resp := call(t, url, http.MethodPost, "/v1.43/containers/create?name=excalibase-limit-0123456789ab", string(body))
			if resp.StatusCode == http.StatusOK || engine.reached("POST /v1.43/containers/create") {
				t.Fatalf("status %d, forwarded %v: NET_ADMIN in %s's namespace", resp.StatusCode, engine.forwarded, target)
			}
		})
	}
}

// The gateway may join a namespace; dressed exactly like the limiter, it still gets no NET_ADMIN.
func TestAnotherJoinImageDressedAsTheLimiterGetsNoNetAdmin(t *testing.T) {
	body := limiterBody(t, func(b map[string]any) { b["Image"] = gatewayImage })
	if err := limiterPolicy().CheckCreate("excalibase-limit-0123456789ab", body); !errors.Is(err, ErrRefused) {
		t.Fatalf("err = %v, want refused", err)
	}
}

// The Docker client sends the capability as CAP_NET_ADMIN, so that spelling must pass.
func TestTheLimiterMayHoldNetAdminSpelledTheWayTheDockerClientSendsIt(t *testing.T) {
	body := limiterBody(t, func(b map[string]any) { hostConfig(b)["CapAdd"] = []any{"CAP_NET_ADMIN"} })
	if err := limiterPolicy().CheckCreate("excalibase-limit-0123456789ab", body); err != nil {
		t.Fatalf("limiter create refused: %v", err)
	}
}
