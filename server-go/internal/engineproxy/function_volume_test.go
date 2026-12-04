package engineproxy

import (
	"net/http"
	"testing"
)

// EXC-965: a function runtime's secret lives in a volume only that runtime mounts, read-only. The
// platform fills it through a container it never starts; nothing else mounts it, and the runtime
// mounts nothing else.

const (
	fnSecretVolume = "excalibase-proj-fnsecret-0123456789ab"
	fnOther        = "excalibase-proj-fnsecret-ba9876543210"
	fnShared       = "excalibase-proj-probe-shared"
)

func functionVolumeEngine(t *testing.T) (*fakeEngine, string) {
	t.Helper()
	engine, proxy := volumeEngine(t)
	engine.volumes["excalibase-proj-fnsecret-second"] = map[string]string{"excalibase.managed": "true", FunctionOwnerLabel: "fn1"}
	engine.volumes[fnSecretVolume] = map[string]string{"excalibase.managed": "true", FunctionOwnerLabel: "fn1"}
	engine.volumes[fnShared] = map[string]string{"excalibase.managed": "true", SharedReadOnlyLabel: "true"}
	engine.volumes[fnOther] = map[string]string{"excalibase.managed": "true", FunctionOwnerLabel: "fn2"}
	return engine, proxy
}

func runtimeLabels(function string) map[string]any {
	return map[string]any{"excalibase.component": ComponentFunctionRuntime, FunctionOwnerLabel: function}
}

func fillerLabels(function string) map[string]any {
	return map[string]any{"excalibase.component": "function-secret-fill", FunctionOwnerLabel: function, SharedFillLabel: "true"}
}

func mountsCreate(t *testing.T, labels map[string]any, mounts ...map[string]any) string {
	t.Helper()
	return string(createBody(t, func(b map[string]any) {
		all := map[string]any{"excalibase.managed": "true"}
		for key, value := range labels {
			all[key] = value
		}
		b["Labels"] = all
		list := []any{}
		for _, m := range mounts {
			list = append(list, m)
		}
		hostConfig(b)["Mounts"] = list
	}))
}

func volumeMount(source string, readOnly bool) map[string]any {
	return map[string]any{"Type": "volume", "Source": source, "Target": "/run/secrets", "ReadOnly": readOnly}
}

func TestAFunctionSecretVolumeIsMountedOnlyByItsRuntimeReadOnlyAndItsFiller(t *testing.T) {
	cases := []struct {
		name    string
		labels  map[string]any
		mounts  []map[string]any
		allowed bool
	}{
		{"its runtime, read-only", runtimeLabels("fn1"), []map[string]any{volumeMount(fnSecretVolume, true)}, true},
		{"its runtime, writable", runtimeLabels("fn1"), []map[string]any{volumeMount(fnSecretVolume, false)}, false},
		{"another function's runtime", runtimeLabels("fn2"), []map[string]any{volumeMount(fnSecretVolume, true)}, false},
		{"a runtime with no function label", map[string]any{"excalibase.component": ComponentFunctionRuntime}, []map[string]any{volumeMount(fnSecretVolume, true)}, false},
		{"an app of a project", map[string]any{"excalibase.project": "p1", "excalibase.app": "a1"}, []map[string]any{volumeMount(fnSecretVolume, true)}, false},
		{"an app claiming the function label", map[string]any{"excalibase.component": "app", FunctionOwnerLabel: "fn1"}, []map[string]any{volumeMount(fnSecretVolume, true)}, false},
		{"its filler, writable", fillerLabels("fn1"), []map[string]any{volumeMount(fnSecretVolume, false)}, true},
		{"another function's filler", fillerLabels("fn2"), []map[string]any{volumeMount(fnSecretVolume, false)}, false},
		{"a filler of no function", map[string]any{SharedFillLabel: "true"}, []map[string]any{volumeMount(fnSecretVolume, false)}, false},
		{"its runtime and a second volume of its own", runtimeLabels("fn1"), []map[string]any{volumeMount(fnSecretVolume, true), volumeMount("excalibase-proj-fnsecret-second", true)}, false},
		{"its runtime and another function's volume", runtimeLabels("fn1"), []map[string]any{volumeMount(fnSecretVolume, true), volumeMount(fnOther, true)}, false},
		{"a runtime that also carries an app's labels, on the app's disk", map[string]any{"excalibase.component": ComponentFunctionRuntime, "excalibase.project": "p1", "excalibase.app": "a1"}, []map[string]any{volumeMount("excalibase-proj-disk-a1", true)}, false},
		{"an app with the fill label, writable", map[string]any{"excalibase.component": "app", FunctionOwnerLabel: "fn1", SharedFillLabel: "true"}, []map[string]any{volumeMount(fnSecretVolume, false)}, false},
		{"its runtime and an app's disk", runtimeLabels("fn1"), []map[string]any{volumeMount(fnSecretVolume, true), volumeMount("excalibase-proj-disk-a1", true)}, false},
		{"a runtime mounting a project's disk alone", runtimeLabels("fn1"), []map[string]any{volumeMount("excalibase-proj-disk-a1", true)}, false},
		{"its filler without the fill label, writable", map[string]any{"excalibase.component": "function-secret-fill", FunctionOwnerLabel: "fn1"}, []map[string]any{volumeMount(fnSecretVolume, false)}, false},
		{"its runtime and a shared read-only volume alone", runtimeLabels("fn1"), []map[string]any{volumeMount(fnShared, true)}, false},
		{"a runtime with no volume", runtimeLabels("fn1"), nil, true},
	}
	for _, tc := range cases {
		engine, proxy := functionVolumeEngine(t)
		call(t, proxy, http.MethodPost, "/v1.47/containers/create?name=excalibase-fn-x", mountsCreate(t, tc.labels, tc.mounts...))
		if got := engine.reached("POST /v1.47/containers/create"); got != tc.allowed {
			t.Errorf("%s: forwarded %v, want %v", tc.name, got, tc.allowed)
		}
	}
}

func TestAFunctionRuntimeTakesNoBindOfTheSecretVolume(t *testing.T) {
	engine, proxy := functionVolumeEngine(t)
	call(t, proxy, http.MethodPost, "/v1.47/containers/create?name=excalibase-fn-x",
		mountingCreate(t, runtimeLabels("fn1"), fnSecretVolume, true))
	if engine.reached("POST /v1.47/containers/create") {
		t.Fatal("a bind mounted the secret volume")
	}
}

func TestAFunctionSecretVolumeNeedsItsOwnerAtCreate(t *testing.T) {
	policy := Policy{ManagedLabel: "excalibase.managed", VolumePrefix: "excalibase-proj-"}
	if err := policy.CheckVolumeCreate([]byte(`{"Name":"` + fnSecretVolume + `","Labels":{"excalibase.managed":"true","` + FunctionOwnerLabel + `":"fn1"}}`)); err != nil {
		t.Fatalf("a function volume was refused: %v", err)
	}
}

// The filler of a function's secret volume is only ever copied into, as the probe's filler is.
func TestAFunctionSecretFillerIsNeverStarted(t *testing.T) {
	engine, proxy := newProxy(t)
	engine.containers["excalibase-fnsecret-fill"] = map[string]string{"excalibase.managed": "true", SharedFillLabel: "true", FunctionOwnerLabel: "fn1"}
	resp := call(t, proxy.URL, http.MethodPost, "/v1.47/containers/excalibase-fnsecret-fill/start", "")
	if resp.StatusCode != http.StatusForbidden || engine.reached("POST /v1.47/containers/excalibase-fnsecret-fill/start") {
		t.Fatalf("the filler was started: status %d", resp.StatusCode)
	}
}
