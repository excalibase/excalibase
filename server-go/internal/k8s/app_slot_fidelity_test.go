package k8s

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
)

func asJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// A second copy must run what the first runs: any field the render derives from the app or its options (limits,
// the bandwidth cap, probes, runtime class, sandbox settings, ports, arguments, pull login) has to reach it, or a
// switch changes behaviour silently.
func TestIntoSlot_TheSecondCopyRunsWhatTheFirstRuns(t *testing.T) {
	app := fullApp()
	app.Args = []string{"serve", "--port=$(PORT)"}
	options := testRenderOptions
	options.Limits = config.PlanLimits{EgressBitsPerSecond: 1_000_000, DenyWebSocket: true}
	options.PullAuth = &RegistryAuth{Registry: "ghcr.io", Username: "robot", Password: "pull-secret"}
	render := func() *AppWorkload {
		workload, err := RenderAppWorkload(testNamespace, app, newResolver(), options)
		if err != nil {
			t.Fatal(err)
		}
		return workload
	}
	blue, err := render().IntoSlot(SlotBlue)
	if err != nil {
		t.Fatal(err)
	}
	green, err := render().IntoSlot(SlotGreen)
	if err != nil {
		t.Fatal(err)
	}
	if blue.PullSecret == nil || green.PullSecret == nil {
		t.Fatal("the pull login was not rendered: the test would not see a slot that drops it")
	}
	if blue.Deployment.Spec.Template.Annotations[egressBandwidthAnnotation] == "" {
		t.Fatal("the bandwidth cap was not rendered: the test would not see a slot that drops it")
	}
	greenPod := asJSON(t, green.Deployment.Spec.Template.Spec)
	greenPod = strings.ReplaceAll(greenPod, green.EnvSecret.Name, blue.EnvSecret.Name)
	greenPod = strings.ReplaceAll(greenPod, green.PullSecret.Name, blue.PullSecret.Name)
	if got, want := greenPod, asJSON(t, blue.Deployment.Spec.Template.Spec); got != want {
		t.Errorf("the green pod differs from the blue pod beyond its own secrets:\n green %s\n blue  %s", got, want)
	}
	if !strings.Contains(asJSON(t, green.Deployment.Spec.Template.Spec.ImagePullSecrets), green.PullSecret.Name) {
		t.Error("the green pods do not pull with the green copy's own login")
	}
	if got, want := asJSON(t, green.Deployment.Spec.Template.Annotations), asJSON(t, blue.Deployment.Spec.Template.Annotations); got != want {
		t.Errorf("pod annotations (env revision, bandwidth cap) differ: green %s, blue %s", got, want)
	}
	greenLabels := maps.Clone(green.Deployment.Spec.Template.Labels)
	greenLabels[slotLabel] = string(SlotBlue)
	if got, want := asJSON(t, greenLabels), asJSON(t, blue.Deployment.Spec.Template.Labels); got != want {
		t.Errorf("pod labels differ beyond the slot: green %s, blue %s", got, want)
	}
	if got, want := asJSON(t, green.Deployment.Spec.Strategy)+asJSON(t, green.Deployment.Spec.Replicas), asJSON(t, blue.Deployment.Spec.Strategy)+asJSON(t, blue.Deployment.Spec.Replicas); got != want {
		t.Errorf("rollout settings differ: %s vs %s", got, want)
	}
	if asJSON(t, green.EnvSecret.Data) != asJSON(t, blue.EnvSecret.Data) {
		t.Error("the green copy was given other variable values")
	}
	if green.Deployment.Annotations[appDeployAnnotation] != blue.Deployment.Annotations[appDeployAnnotation] {
		t.Error("the green copy carries another deploy id")
	}
}

// A deploy freezes the app into a DeployConfig and a redeploy renders from that; whatever the render reads from the
// app has to survive the round trip, the disk being the one thing a deploy takes from the app itself.
func TestDeployConfig_ARenderedRedeployMatchesTheRenderOfTheApp(t *testing.T) {
	cases := map[string]func(*apphost.App){
		"a plain app": func(*apphost.App) {},
		"an internal app": func(app *apphost.App) {
			app.Internal, app.Port, app.HealthCheckPath, app.InternalPorts = true, 0, "", []apphost.InternalPort{{Port: 5432, Protocol: "TCP"}}
		},
		"with arguments": func(app *apphost.App) { app.Args = []string{"serve"} },
		"with a disk":    func(app *apphost.App) { app.Disk, app.Replicas = &apphost.AppDisk{MountPath: "/data", Size: "1Gi"}, 1 },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			app := fullAppWithID("app-01h")
			change(app)
			restored := apphost.ConfigFromApp(app).ToApp(app.ID, app.ProjectID, app.Name)
			restored.Disk = app.Disk
			want, err := RenderAppWorkload(testNamespace, app, newResolver(), testRenderOptions)
			if err != nil {
				t.Fatal(err)
			}
			got, err := RenderAppWorkload(testNamespace, restored, newResolver(), testRenderOptions)
			if err != nil {
				t.Fatal(err)
			}
			if asJSON(t, got) != asJSON(t, want) {
				t.Errorf("the redeploy renders something else than the app:\n redeploy %s\n app      %s", asJSON(t, got), asJSON(t, want))
			}
		})
	}
}
