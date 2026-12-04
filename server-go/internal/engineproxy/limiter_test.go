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

const limiterCDCNetwork = "excalibase-proj-cdc"

func limiterPolicy() Policy {
	policy := joinPolicy()
	policy.LimiterImages = []string{limiterImage}
	policy.CDCNetwork = limiterCDCNetwork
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
		body["Entrypoint"] = []any{"tc"}
		body["Cmd"] = limiterArgs("1000000bit", "32kbit", "400ms")
		body["User"] = "0"
		delete(body, "Env")
		hostConfig(body)["RestartPolicy"] = map[string]any{"Name": "", "MaximumRetryCount": 0}
		// The Docker SDK sends a zeroed console size, a list of two zeros.
		hostConfig(body)["ConsoleSize"] = []any{0, 0}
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

func limiterArgs(rate, burst, latency string) []any {
	return []any{"qdisc", "replace", "dev", "eth0", "root", "tbf", "rate", rate, "burst", burst, "latency", latency}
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
		"excalibase-limit-live":   {"excalibase.managed": "true", "excalibase.component": "egress-limiter"},
		"excalibase-p1-lookalike": {"excalibase.managed": "true", "excalibase.component": ""},
		"excalibase-app-shared":   {"excalibase.managed": "true", "excalibase.component": "app"},
		"excalibase-app-twonets":  {"excalibase.managed": "true", "excalibase.component": "app"},
		"excalibase-app-nonet":    {"excalibase.managed": "true", "excalibase.component": "app"},
		"excalibase-app-builds":   {"excalibase.managed": "true", "excalibase.component": "app"},
		"excalibase-app-cdc":      {"excalibase.managed": "true", "excalibase.component": "app"},
		"excalibase-limit-other":  {"excalibase.managed": "true", "excalibase.component": "egress-limiter"},
		"excalibase-fn-live":      {"excalibase.managed": "true", "excalibase.component": ComponentFunctionRuntime},
		"excalibase-fn-shared":    {"excalibase.managed": "true", "excalibase.component": ComponentFunctionRuntime},
	})
	engine.images = map[string]string{"excalibase-limit-live": limiterImage, "excalibase-p1-lookalike": limiterImage,
		"excalibase-limit-other": otherImage}
	engine.networks = map[string][]string{
		appContainerName:         {"excalibase-proj-p1"},
		"excalibase-app-shared":  {"excalibase-tenants"},
		"excalibase-app-twonets": {"excalibase-proj-p1", "excalibase-tenants"},
		// Under the project prefix, but not a project's own network.
		"excalibase-app-builds": {limiterPolicy().NetworkPrefix + BuildEgressNetwork},
		"excalibase-app-cdc":    {limiterCDCNetwork},
		// EXC-965: a function runtime sits on its own network, under the project prefix.
		"excalibase-fn-live":   {limiterPolicy().NetworkPrefix + FunctionNetworkPrefix + "0123456789ab"},
		"excalibase-fn-shared": {limiterPolicy().NetworkPrefix + FunctionNetworkPrefix + "0123456789ab", "excalibase-tenants"},
	}
	return engine, proxy.URL
}

func TestHandlerForwardsALimiterJoiningAnApp(t *testing.T) {
	engine, url := newLimiterProxy(t)
	resp := call(t, url, http.MethodPost, "/v1.43/containers/create?name=excalibase-limit-0123456789ab", string(limiterBody(t, nil)))
	if resp.StatusCode != http.StatusOK || !engine.reached("POST /v1.43/containers/create") {
		t.Fatalf("status %d, forwarded %v", resp.StatusCode, engine.forwarded)
	}
}

// EXC-965: the plan's outbound cap reaches a function runtime on a single host as it reaches an app.
func TestHandlerForwardsALimiterJoiningAFunctionRuntimeOnItsOwnNetwork(t *testing.T) {
	engine, url := newLimiterProxy(t)
	resp := call(t, url, http.MethodPost, "/v1.43/containers/create?name=excalibase-limit-0123456789ab", string(limiterBody(t, setMode("container:excalibase-fn-live"))))
	if resp.StatusCode != http.StatusOK || !engine.reached("POST /v1.43/containers/create") {
		t.Fatalf("status %d, forwarded %v", resp.StatusCode, engine.forwarded)
	}
	resp = call(t, url, http.MethodPost, "/v1.43/containers/create?name=excalibase-limit-0123456789ac", string(limiterBody(t, setMode("container:excalibase-fn-shared"))))
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("a function runtime also on a shared network was admitted: %d", resp.StatusCode)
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

func TestTheLimiterRunsTcAndNothingElse(t *testing.T) {
	cases := map[string]func(map[string]any){
		"a shell entrypoint":    func(b map[string]any) { b["Entrypoint"] = []any{"sh"} },
		"no entrypoint":         func(b map[string]any) { delete(b, "Entrypoint") },
		"tc with a second word": func(b map[string]any) { b["Entrypoint"] = []any{"tc", "-batch"} },
		"another binary's path": func(b map[string]any) { b["Entrypoint"] = []any{"/bin/tc"} },
		"an extra argument":     func(b map[string]any) { b["Cmd"] = append(limiterArgs("1000000bit", "32kbit", "400ms"), "-force") },
		"another interface": func(b map[string]any) {
			b["Cmd"] = limiterArgs("1000000bit", "32kbit", "400ms")
			b["Cmd"].([]any)[3] = "lo"
		},
		"a rate that is no number": func(b map[string]any) { b["Cmd"] = limiterArgs("fastbit", "32kbit", "400ms") },
		"a rate with a suffix":     func(b map[string]any) { b["Cmd"] = limiterArgs("1000000bit;sh", "32kbit", "400ms") },
		"a burst unit":             func(b map[string]any) { b["Cmd"] = limiterArgs("1000000bit", "32gbit", "400ms") },
		"a latency unit":           func(b map[string]any) { b["Cmd"] = limiterArgs("1000000bit", "32kbit", "400s") },
		"no command":               func(b map[string]any) { delete(b, "Cmd") },
		"another user":             func(b map[string]any) { b["User"] = "1000" },
		"a writable root":          setHost("ReadonlyRootfs", false),
		"a tmpfs":                  setHost("Tmpfs", map[string]any{"/x": "exec"}),
		"a mount":                  setHost("Mounts", []any{map[string]any{"Type": "volume", "Source": "excalibase-proj-v", "Target": "/m"}}),
		"a bind":                   setHost("Binds", []any{"excalibase-proj-v:/m"}),
		"a device":                 setHost("Devices", []any{map[string]any{"PathOnHost": "/dev/net/tun", "PathInContainer": "/dev/net/tun"}}),
		"volumes from an app":      setHost("VolumesFrom", []any{"excalibase-app"}),
		"an environment":           func(b map[string]any) { b["Env"] = []any{"LD_PRELOAD=/x"} },
		"a working directory":      func(b map[string]any) { b["WorkingDir"] = "/tmp" },
		"the wrong component": func(b map[string]any) {
			b["Labels"] = map[string]any{"excalibase.managed": "true", "excalibase.component": "app"}
		},
		"no component": func(b map[string]any) { b["Labels"] = map[string]any{"excalibase.managed": "true"} },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			if err := limiterPolicy().CheckCreate("excalibase-limit-0123456789ab", limiterBody(t, mutate)); !errors.Is(err, ErrRefused) {
				t.Fatalf("err = %v, want refused", err)
			}
		})
	}
}

func TestTheLimiterImageIsHeldToTheShapeEvenWithoutNetAdmin(t *testing.T) {
	body := limiterBody(t, func(b map[string]any) {
		hostConfig(b)["CapAdd"] = nil
		b["Entrypoint"] = []any{"sh"}
	})
	if err := limiterPolicy().CheckCreate("excalibase-limit-0123456789ab", body); !errors.Is(err, ErrRefused) {
		t.Fatalf("a shell in an app's namespace from the limiter image: %v", err)
	}
}

func TestTheLimiterAcceptsAnyBurstAndLatencyOfTheRightShape(t *testing.T) {
	body := limiterBody(t, func(b map[string]any) { b["Cmd"] = limiterArgs("100000000bit", "400000kbit", "400ms") })
	if err := limiterPolicy().CheckCreate("excalibase-limit-0123456789ab", body); err != nil {
		t.Fatalf("refused: %v", err)
	}
}

func TestNoExecAndNoArchiveOnTheLimiter(t *testing.T) {
	for name, target := range map[string]string{
		"a labelled limiter":                            "excalibase-limit-live",
		"a container of the limiter image alone":        "excalibase-p1-lookalike",
		"a limiter-labelled container of another image": "excalibase-limit-other",
	} {
		for _, call_ := range []struct{ method, path string }{
			{http.MethodPost, "/exec"}, {http.MethodPut, "/archive"}, {http.MethodGet, "/archive"},
		} {
			t.Run(name+" "+call_.method+call_.path, func(t *testing.T) {
				engine, url := newLimiterProxy(t)
				resp := call(t, url, call_.method, "/v1.43/containers/"+target+call_.path, `{"Cmd":["sh"]}`)
				if resp.StatusCode == http.StatusOK || engine.reached(call_.method+" /v1.43/containers/"+target+call_.path) {
					t.Fatalf("status %d, forwarded %v", resp.StatusCode, engine.forwarded)
				}
			})
		}
	}
}

func TestAnAppStillTakesAnExec(t *testing.T) {
	engine, url := newLimiterProxy(t)
	resp := call(t, url, http.MethodPost, "/v1.43/containers/"+appContainerName+"/exec", `{"Cmd":["`+AppProbePath+`","tcp","8080"]}`)
	if resp.StatusCode != http.StatusOK || !engine.reached("POST /v1.43/containers/"+appContainerName+"/exec") {
		t.Fatalf("status %d, forwarded %v", resp.StatusCode, engine.forwarded)
	}
}

func TestTheLimiterJoinsOnlyAnAppOnItsOwnProjectNetwork(t *testing.T) {
	for name, target := range map[string]string{
		"an app on the shared tenants network": "excalibase-app-shared",
		"an app also on the shared network":    "excalibase-app-twonets",
		"an app on no network":                 "excalibase-app-nonet",
		"an app on the builds' proxy network":  "excalibase-app-builds",
		"an app on the CDC network":            "excalibase-app-cdc",
	} {
		t.Run(name, func(t *testing.T) {
			engine, url := newLimiterProxy(t)
			body := limiterBody(t, setMode("container:"+target))
			resp := call(t, url, http.MethodPost, "/v1.43/containers/create?name=excalibase-limit-0123456789ab", string(body))
			if resp.StatusCode == http.StatusOK || engine.reached("POST /v1.43/containers/create") {
				t.Fatalf("status %d, forwarded %v", resp.StatusCode, engine.forwarded)
			}
		})
	}
}

func TestTheLimiterTakesNoTopLevelFieldBeyondItsAllowlist(t *testing.T) {
	refused := map[string]any{
		"Healthcheck":     map[string]any{"Test": []any{"CMD", "sh", "-c", "id"}, "Interval": 1000000000},
		"Volumes":         map[string]any{"/data": map[string]any{}},
		"Shell":           []any{"/bin/sh", "-c"},
		"Tty":             true,
		"OpenStdin":       true,
		"AttachStdin":     true,
		"AttachStdout":    true,
		"AttachStderr":    true,
		"StdinOnce":       true,
		"Env":             []any{"A=1"},
		"WorkingDir":      "/tmp",
		"ExposedPorts":    map[string]any{"80/tcp": map[string]any{}},
		"Hostname":        "tc",
		"Domainname":      "example.org",
		"NetworkDisabled": true,
		"MacAddress":      "02:42:ac:11:00:02",
		"StopSignal":      "SIGUSR1",
		"StopTimeout":     5,
		"OnBuild":         []any{"RUN sh"},
		"ArgsEscaped":     true,
	}
	for field, value := range refused {
		t.Run(field, func(t *testing.T) {
			body := limiterBody(t, func(b map[string]any) { b[field] = value })
			if err := limiterPolicy().CheckCreate("excalibase-limit-0123456789ab", body); !errors.Is(err, ErrRefused) {
				t.Fatalf("%s on the limiter: %v", field, err)
			}
		})
	}
}

func TestTheLimiterTakesNoHostConfigFieldBeyondItsAllowlist(t *testing.T) {
	refused := map[string]any{
		"Memory": 1 << 20, "PidsLimit": 100, "Init": true, "ShmSize": 1 << 20, "Privileged": true,
		"Ulimits": []any{map[string]any{"Name": "nofile", "Soft": 1, "Hard": 1}},
		"Tmpfs":   map[string]any{"/x": ""}, "Mounts": []any{map[string]any{"Type": "tmpfs", "Target": "/x"}},
		"Binds": []any{"v:/m"}, "Devices": []any{map[string]any{"PathOnHost": "/dev/net/tun"}},
		"EmptyDeviceEntry": []any{map[string]any{}}, "NestedList": []any{[]any{}},
		"VolumesFrom": []any{"app"}, "DnsSearch": []any{"excalibase.internal"}, "DnsOptions": []any{"ndots:1"},
		"LogConfig": map[string]any{"Type": "syslog"}, "UsernsMode": "host", "IpcMode": "host", "PidMode": "host",
		"CgroupnsMode": "host", "Sysctls": map[string]any{"net.ipv4.ip_forward": "1"},
		"PortBindings": map[string]any{"80/tcp": []any{map[string]any{"HostPort": "80"}}},
		"CapAddExtra":  []any{"x"}, "Runtime": "runsc", "OomKillDisable": true, "CpuShares": 2,
	}
	for field, value := range refused {
		t.Run(field, func(t *testing.T) {
			body := limiterBody(t, func(b map[string]any) { hostConfig(b)[field] = value })
			if err := limiterPolicy().CheckCreate("excalibase-limit-0123456789ab", body); !errors.Is(err, ErrRefused) {
				t.Fatalf("HostConfig.%s on the limiter: %v", field, err)
			}
		})
	}
}

func TestTheLimiterIsNeverRestarted(t *testing.T) {
	for name, policy := range map[string]map[string]any{
		"always":             {"Name": "always"},
		"unless-stopped":     {"Name": "unless-stopped"},
		"on-failure":         {"Name": "on-failure", "MaximumRetryCount": 3},
		"a retry count only": {"Name": "", "MaximumRetryCount": 3},
	} {
		t.Run(name, func(t *testing.T) {
			body := limiterBody(t, setHost("RestartPolicy", policy))
			if err := limiterPolicy().CheckCreate("excalibase-limit-0123456789ab", body); !errors.Is(err, ErrRefused) {
				t.Fatalf("restart %s: %v", name, err)
			}
		})
	}
	for _, name := range []string{"", "no"} {
		body := limiterBody(t, setHost("RestartPolicy", map[string]any{"Name": name, "MaximumRetryCount": 0}))
		if err := limiterPolicy().CheckCreate("excalibase-limit-0123456789ab", body); err != nil {
			t.Errorf("restart %q refused: %v", name, err)
		}
	}
}
