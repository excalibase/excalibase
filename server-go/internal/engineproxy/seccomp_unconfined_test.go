package engineproxy

import (
	"strings"
	"testing"
)

func createWithSeccomp(t *testing.T, options any, mutate func(host, labels map[string]any)) []byte {
	t.Helper()
	return createBody(t, func(b map[string]any) {
		host := hostConfig(b)
		labels, _ := b["Labels"].(map[string]any)
		labels[componentLabel], labels[BuildLabel] = appBuildComponent, "b1"
		host["SecurityOpt"], host["Runtime"] = options, "runsc"
		if mutate != nil {
			mutate(host, labels)
		}
	})
}

// EXC-677: rootless BuildKit makes a user namespace, which Docker's default seccomp profile refuses; gVisor
// applies its own filter. So an app build's step under runsc may drop that profile, and nothing else may.
func TestCheckCreateAdmitsUnconfinedSeccompOnAnAppBuildStepUnderGVisor(t *testing.T) {
	for _, options := range []any{[]any{unconfinedSeccomp}, []any{unconfinedSeccomp, "no-new-privileges"}} {
		if err := testPolicy().CheckCreate("excalibase-build-b1-buildkit", createWithSeccomp(t, options, nil)); err != nil {
			t.Errorf("%v refused: %v", options, err)
		}
	}
}

func TestCheckCreateRefusesUnconfinedSeccompOffAnAppBuildStepUnderGVisor(t *testing.T) {
	cases := map[string]func(host, labels map[string]any){
		"no component":        func(_, l map[string]any) { delete(l, componentLabel) },
		"an app":              func(_, l map[string]any) { l[componentLabel] = "app" },
		"a site build":        func(_, l map[string]any) { l[componentLabel] = "site-build" },
		"no build named":      func(_, l map[string]any) { delete(l, BuildLabel) },
		"an empty build name": func(_, l map[string]any) { l[BuildLabel] = "" },
		"the default runtime": func(h, _ map[string]any) { h["Runtime"] = "" },
		"another runtime":     func(h, _ map[string]any) { h["Runtime"] = "runc" },
		"no runtime":          func(h, _ map[string]any) { delete(h, "Runtime") },
	}
	for name, change := range cases {
		body := createWithSeccomp(t, []any{unconfinedSeccomp}, change)
		err := testPolicy().CheckCreate("excalibase-build-b1-buildkit", body)
		if err == nil || !(strings.Contains(err.Error(), "SecurityOpt") || strings.Contains(err.Error(), "Runtime")) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// EXC-677: only the BuildKit step needs the exemption; every other step of the same build keeps the engine's profile.
func TestCheckCreateRefusesUnconfinedSeccompOnAnAppBuildStepThatIsNotBuildKit(t *testing.T) {
	for name, container := range map[string]string{
		"the prepare step":         "excalibase-build-b1-prepare",
		"the clone step":           "excalibase-build-b1-clone",
		"a lifecycle step":         "excalibase-build-b1-build",
		"another build's buildkit": "excalibase-build-b2-buildkit",
		"a buildkit suffix only":   "excalibase-build-b1-notbuildkit",
		"no build segment":         "excalibase-b1-buildkit",
	} {
		err := testPolicy().CheckCreate(container, createWithSeccomp(t, []any{unconfinedSeccomp}, nil))
		if err == nil || !strings.Contains(err.Error(), "SecurityOpt") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Only that one spelling, only that one option: the rest of what a create may loosen stays refused on a build step too.
func TestCheckCreateRefusesOtherSecurityOptionsOnAnAppBuildStepUnderGVisor(t *testing.T) {
	cases := map[string]any{
		"the colon spelling":  []any{"seccomp:unconfined"},
		"a profile":           []any{"seccomp=default.json"},
		"seccomp in capitals": []any{"seccomp=Unconfined"},
		"apparmor":            []any{"apparmor=unconfined"},
		"selinux off":         []any{"label=disable"},
		"a bare string":       unconfinedSeccomp,
		"one bad among good":  []any{unconfinedSeccomp, "apparmor=unconfined"},
	}
	for name, options := range cases {
		err := testPolicy().CheckCreate("excalibase-build-b1-buildkit", createWithSeccomp(t, options, nil))
		if err == nil || !strings.Contains(err.Error(), "SecurityOpt") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
