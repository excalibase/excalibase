package engineproxy

import (
	"net/http"
	"testing"
)

const (
	probeVolumeName = "excalibase-proj-probe-ab12"
	probeFiller     = "excalibase-vol-probe-ab12-fill"
	attackerFiller  = "excalibase-attacker-fill"
)

// The probe gate: an app runs /.excalibase/probe, so whoever can rewrite that file runs code in
// every app. A caller must not be able to mount the live probe volume writable, nor copy into a
// container that does, once the platform has marked the volume filled.
func TestTheProbeVolumeCannotBeRewrittenOnceItIsReady(t *testing.T) {
	engine, proxy := volumeEngine(t)
	shared := map[string]string{"excalibase.managed": "true", SharedReadOnlyLabel: "true"}
	engine.volumes[probeVolumeName] = shared
	engine.volumes[probeVolumeName+"-ready"] = shared
	engine.containers[probeFiller] = map[string]string{"excalibase.managed": "true", SharedFillLabel: "true"}
	engine.mounts = map[string][]string{probeFiller: {probeVolumeName}}

	// 1. a create labelled as a filler that mounts the live probe volume writable
	create := string(createBody(t, func(b map[string]any) {
		b["Labels"] = map[string]any{"excalibase.managed": "true", SharedFillLabel: "true"}
		hostConfig(b)["Mounts"] = []any{map[string]any{"Type": "volume", "Source": probeVolumeName, "Target": "/.excalibase"}}
	}))
	if resp := call(t, proxy, http.MethodPost, "/v1.47/containers/create?name="+attackerFiller, create); resp.StatusCode != http.StatusForbidden {
		t.Errorf("writable mount of the ready probe volume = %d, want refused", resp.StatusCode)
	}
	// 2. copying into a filler of a ready volume
	if resp := call(t, proxy, http.MethodPut, "/v1.47/containers/"+probeFiller+"/archive?path=/.excalibase", "tar"); resp.StatusCode != http.StatusForbidden {
		t.Errorf("PUT /archive into a filler of a ready volume = %d, want refused", resp.StatusCode)
	}
	// 3. nothing of the chain got through, so the probe an app execs is still the platform's
	if engine.reached("PUT /v1.47/containers/"+probeFiller+"/archive") || engine.reached("POST /v1.47/containers/create") {
		t.Error("a step of the chain reached the engine")
	}
}

// While the volume has no ready marker the platform fills it: that still works.
func TestTheProbeVolumeIsFilledBeforeItIsReady(t *testing.T) {
	engine, proxy := volumeEngine(t)
	engine.volumes[probeVolumeName] = map[string]string{"excalibase.managed": "true", SharedReadOnlyLabel: "true"}
	engine.containers[probeFiller] = map[string]string{"excalibase.managed": "true", SharedFillLabel: "true"}
	engine.mounts = map[string][]string{probeFiller: {probeVolumeName}}
	create := string(createBody(t, func(b map[string]any) {
		b["Labels"] = map[string]any{"excalibase.managed": "true", SharedFillLabel: "true"}
		hostConfig(b)["Mounts"] = []any{map[string]any{"Type": "volume", "Source": probeVolumeName, "Target": "/.excalibase"}}
	}))
	if resp := call(t, proxy, http.MethodPost, "/v1.47/containers/create?name="+probeFiller, create); resp.StatusCode != http.StatusOK {
		t.Errorf("filler create = %d, want forwarded", resp.StatusCode)
	}
	if resp := call(t, proxy, http.MethodPut, "/v1.47/containers/"+probeFiller+"/archive?path=/.excalibase", "tar"); resp.StatusCode != http.StatusOK {
		t.Errorf("filler PUT /archive = %d, want forwarded", resp.StatusCode)
	}
}

// Nothing the platform runs writes into an app's files through the engine, and nothing reads them
// out: builds read only the collect step.
func TestArchiveCallsReachOnlyWhatProvisioningNeeds(t *testing.T) {
	cases := []struct {
		name      string
		container string
		labels    map[string]string
		method    string
		want      int
	}{
		{"PUT into an app", "c-app", map[string]string{"excalibase.managed": "true", AppLabel: "a1", "excalibase.component": "app"}, http.MethodPut, http.StatusForbidden},
		{"PUT into a labelled-only app", "c-app2", map[string]string{"excalibase.managed": "true", AppLabel: "a1"}, http.MethodPut, http.StatusForbidden},
		{"PUT into a predeploy", "c-pre", map[string]string{"excalibase.managed": "true", "excalibase.component": "app-predeploy"}, http.MethodPut, http.StatusForbidden},
		{"GET from an app", "c-app", map[string]string{"excalibase.managed": "true", AppLabel: "a1", "excalibase.component": "app"}, http.MethodGet, http.StatusForbidden},
		{"HEAD from an app", "c-app", map[string]string{"excalibase.managed": "true", AppLabel: "a1", "excalibase.component": "app"}, http.MethodHead, http.StatusForbidden},
		{"GET from a predeploy", "c-pre", map[string]string{"excalibase.managed": "true", "excalibase.component": "app-predeploy"}, http.MethodGet, http.StatusForbidden},
		{"GET from a build's collect step", "c-collect", map[string]string{"excalibase.managed": "true", AppLabel: "a1", "excalibase.component": "collect"}, http.MethodGet, http.StatusOK},
		{"GET from an app disk tool container (a held backup of the disk)", "c-tool", map[string]string{"excalibase.managed": "true", AppLabel: "a1", "excalibase.component": "app-disk-tool"}, http.MethodGet, http.StatusOK},
		{"GET from a database", "c-db", map[string]string{"excalibase.managed": "true"}, http.MethodGet, http.StatusOK},
		{"PUT into a database", "c-db", map[string]string{"excalibase.managed": "true"}, http.MethodPut, http.StatusOK},
		{"GET from a function runtime", "c-fn", map[string]string{"excalibase.managed": "true", "excalibase.component": ComponentFunctionRuntime}, http.MethodGet, http.StatusForbidden},
		{"HEAD from a function runtime", "c-fn", map[string]string{"excalibase.managed": "true", "excalibase.component": ComponentFunctionRuntime}, http.MethodHead, http.StatusForbidden},
		{"PUT into a function runtime", "c-fn", map[string]string{"excalibase.managed": "true", "excalibase.component": ComponentFunctionRuntime}, http.MethodPut, http.StatusForbidden},
		{"GET from a function's secret filler", "c-fill", map[string]string{"excalibase.managed": "true", "excalibase.component": componentFunctionFiller, SharedFillLabel: "true"}, http.MethodGet, http.StatusForbidden},
		{"PUT into a function's secret filler", "c-fill", map[string]string{"excalibase.managed": "true", "excalibase.component": componentFunctionFiller, SharedFillLabel: "true"}, http.MethodPut, http.StatusOK},
	}
	for _, tc := range cases {
		engine, proxy := newProxy(t)
		engine.containers[tc.container] = tc.labels
		resp := call(t, proxy.URL, tc.method, "/v1.47/containers/"+tc.container+"/archive?path=/x", "")
		if resp.StatusCode != tc.want {
			t.Errorf("%s = %d, want %d", tc.name, resp.StatusCode, tc.want)
		}
	}
}

// The marker is what makes the probe volume final: deleting it would let a writable filler back in,
// so the whole chain (delete the marker, mount writable, copy over the probe) must stop at the first step.
func TestTheReadyMarkerCannotBeDeletedWhileItsVolumeExists(t *testing.T) {
	engine, proxy := volumeEngine(t)
	shared := map[string]string{"excalibase.managed": "true", SharedReadOnlyLabel: "true"}
	engine.volumes[probeVolumeName] = shared
	engine.volumes[probeVolumeName+"-ready"] = shared
	engine.containers[probeFiller] = map[string]string{"excalibase.managed": "true", SharedFillLabel: "true"}
	engine.mounts = map[string][]string{probeFiller: {probeVolumeName}}

	if resp := call(t, proxy, http.MethodDelete, "/v1.47/volumes/"+probeVolumeName+"-ready", ""); resp.StatusCode != http.StatusForbidden {
		t.Errorf("DELETE of the marker of an existing volume = %d, want refused", resp.StatusCode)
	}
	create := string(createBody(t, func(b map[string]any) {
		b["Labels"] = map[string]any{"excalibase.managed": "true", SharedFillLabel: "true"}
		hostConfig(b)["Mounts"] = []any{map[string]any{"Type": "volume", "Source": probeVolumeName, "Target": "/.excalibase"}}
	}))
	if resp := call(t, proxy, http.MethodPost, "/v1.47/containers/create?name="+attackerFiller, create); resp.StatusCode != http.StatusForbidden {
		t.Errorf("writable mount after the delete attempt = %d, want refused", resp.StatusCode)
	}
	if resp := call(t, proxy, http.MethodPut, "/v1.47/containers/"+probeFiller+"/archive?path=/.excalibase", "tar"); resp.StatusCode != http.StatusForbidden {
		t.Errorf("PUT /archive after the delete attempt = %d, want refused", resp.StatusCode)
	}
}

// Cleanup still works: a marker whose volume is gone, and the volume itself, may be deleted.
func TestAnOrphanMarkerAndAVolumeCanBeDeleted(t *testing.T) {
	engine, proxy := volumeEngine(t)
	shared := map[string]string{"excalibase.managed": "true", SharedReadOnlyLabel: "true"}
	engine.volumes["excalibase-proj-probe-old-ready"] = shared
	engine.volumes["excalibase-proj-probe-new"] = shared
	engine.volumes["excalibase-proj-probe-new-ready"] = shared
	for _, name := range []string{"excalibase-proj-probe-old-ready", "excalibase-proj-probe-new"} {
		if resp := call(t, proxy, http.MethodDelete, "/v1.47/volumes/"+name, ""); resp.StatusCode != http.StatusOK {
			t.Errorf("DELETE %s = %d, want forwarded", name, resp.StatusCode)
		}
	}
	// After the base is deleted its marker may go too.
	if resp := call(t, proxy, http.MethodDelete, "/v1.47/volumes/excalibase-proj-probe-new-ready", ""); resp.StatusCode != http.StatusOK {
		t.Errorf("DELETE of the marker once its volume is gone = %d, want forwarded", resp.StatusCode)
	}
}

// When the engine cannot say whether the volume exists, the marker stays.
func TestTheReadyMarkerStaysWhenTheEngineCannotAnswer(t *testing.T) {
	engine, proxy := volumeEngine(t)
	shared := map[string]string{"excalibase.managed": "true", SharedReadOnlyLabel: "true"}
	engine.volumes[probeVolumeName+"-ready"] = shared
	engine.brokenVolumes = map[string]bool{probeVolumeName: true}
	if resp := call(t, proxy, http.MethodDelete, "/v1.47/volumes/"+probeVolumeName+"-ready", ""); resp.StatusCode == http.StatusOK {
		t.Errorf("DELETE of a marker while its volume cannot be inspected = %d, want refused", resp.StatusCode)
	}
}

// A prune would remove every unused volume, markers included: the proxy has no such call.
func TestVolumePruneIsRefused(t *testing.T) {
	engine, proxy := volumeEngine(t)
	for _, method := range []string{http.MethodPost, http.MethodDelete} {
		if resp := call(t, proxy, method, "/v1.47/volumes/prune", ""); resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s /volumes/prune = %d, want refused", method, resp.StatusCode)
		}
	}
	if engine.reached("POST /v1.47/volumes/prune") {
		t.Error("a prune reached the engine")
	}
}
