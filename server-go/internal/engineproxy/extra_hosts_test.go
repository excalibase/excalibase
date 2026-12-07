package engineproxy

import (
	"strings"
	"testing"
)

func createWithExtraHosts(t *testing.T, hosts any) []byte {
	t.Helper()
	return createBody(t, func(b map[string]any) {
		hostConfig(b)["ExtraHosts"] = hosts
		labels, _ := b["Labels"].(map[string]any)
		labels[componentLabel], labels[BuildLabel] = appBuildComponent, "b1"
	})
}

// Only an app build's step may carry hosts entries at all: no app, database or site build needs one.
func TestCheckCreateRefusesHostsOnAnythingButAnAppBuildStep(t *testing.T) {
	pins := []any{"ttl.sh:127.0.0.1"}
	cases := map[string]func(labels map[string]any){
		"no component":        func(l map[string]any) { delete(l, componentLabel) },
		"an app":              func(l map[string]any) { l[componentLabel] = "app" },
		"a site build":        func(l map[string]any) { l[componentLabel] = "site-build" },
		"no build named":      func(l map[string]any) { delete(l, BuildLabel) },
		"an empty build name": func(l map[string]any) { l[BuildLabel] = "" },
	}
	for name, change := range cases {
		body := createBody(t, func(b map[string]any) {
			hostConfig(b)["ExtraHosts"] = pins
			labels, _ := b["Labels"].(map[string]any)
			labels[componentLabel], labels[BuildLabel] = appBuildComponent, "b1"
			change(labels)
		})
		err := testPolicy().CheckCreate("excalibase-build-b1-clone", body)
		if err == nil || !strings.Contains(err.Error(), "ExtraHosts") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// EXC-677: an app build's steps pin the blocked registries to the step's own loopback. That is the one thing
// a hosts entry may say: a name sent anywhere else could be the host or another container.
func TestCheckCreateAdmitsHostsPinnedToTheContainersOwnLoopback(t *testing.T) {
	pins := []any{"ttl.sh:127.0.0.1", "ttl.sh:::1", "registry-1.docker.io:127.0.0.1"}
	if err := testPolicy().CheckCreate("excalibase-build-b1-clone", createWithExtraHosts(t, pins)); err != nil {
		t.Fatalf("loopback pins refused: %v", err)
	}
	if err := testPolicy().CheckCreate("excalibase-build-b1-clone", createWithExtraHosts(t, []any{})); err != nil {
		t.Fatalf("no hosts refused: %v", err)
	}
}

func TestCheckCreateRefusesAHostsEntryThatLeavesTheContainer(t *testing.T) {
	cases := map[string]any{
		"the host's gateway":       []any{"db:host-gateway"},
		"a private address":        []any{"db:10.0.0.5"},
		"a public address":         []any{"registry.npmjs.org:203.0.113.9"},
		"another loopback address": []any{"db:127.0.0.2"},
		"the unspecified address":  []any{"db:0.0.0.0"},
		"a longer loopback":        []any{"db:127.0.0.10"},
		"a longer v6 address":      []any{"db:::10.0.0.5"},
		"a trailing dot":           []any{"db:127.0.0.1."},
		"a trailing space":         []any{"db:127.0.0.1 "},
		"a mapped address":         []any{"db:::ffff:10.0.0.5"},
		"the newer spelling":       []any{"db=10.0.0.5"},
		"a loopback pin spelt new": []any{"db=127.0.0.1"},
		"no name":                  []any{":127.0.0.1"},
		"a name with a space":      []any{"db x:127.0.0.1"},
		"a name with a newline":    []any{"db\n10.0.0.5 api:127.0.0.1"},
		"one bad among good":       []any{"ttl.sh:127.0.0.1", "db:10.0.0.5"},
		"a bare string":            "db:127.0.0.1",
		"an entry that is no text": []any{map[string]any{"db": "127.0.0.1"}},
	}
	for name, hosts := range cases {
		err := testPolicy().CheckCreate("excalibase-build-b1-clone", createWithExtraHosts(t, hosts))
		if err == nil || !strings.Contains(err.Error(), "ExtraHosts") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
