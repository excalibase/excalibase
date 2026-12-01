package k8s

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

func renderWithFastProbes(t *testing.T, disk bool, fast bool) *AppWorkload {
	t.Helper()
	app := minimalApp()
	app.ID = "app-01h"
	if disk {
		app.Disk = &apphost.AppDisk{MountPath: "/data", Size: "1Gi"}
	}
	opts := testRenderOptions
	opts.FastSwitchProbes = fast
	workload, err := RenderAppWorkload(testNamespace, app, newResolver(), opts)
	if err != nil {
		t.Fatal(err)
	}
	return workload
}

func TestFastSwitchProbes_ADiskAppIsProbedOftenSoItIsRoutedTheMomentItServes(t *testing.T) {
	container := renderWithFastProbes(t, true, true).Deployment.Spec.Template.Spec.Containers[0]
	startup := container.StartupProbe
	if startup == nil || startup.PeriodSeconds != 1 {
		t.Fatalf("a startup probe every second finds the moment the app opens its port: %+v", startup)
	}
	if startup.FailureThreshold < 1800 {
		t.Errorf("failure threshold %d would kill an app that boots slowly before the longest deploy timeout", startup.FailureThreshold)
	}
	if container.ReadinessProbe.InitialDelaySeconds != 0 || container.ReadinessProbe.PeriodSeconds != 2 {
		t.Errorf("readiness %+v", container.ReadinessProbe)
	}
	if container.ReadinessProbe.FailureThreshold < 3 {
		t.Errorf("a single slow answer must not take a serving app out of its Service: %+v", container.ReadinessProbe)
	}
}

func TestFastSwitchProbes_StartupAndReadinessCheckTheSamePlace(t *testing.T) {
	container := renderWithFastProbes(t, true, true).Deployment.Spec.Template.Spec.Containers[0]
	if container.StartupProbe.HTTPGet != nil || container.ReadinessProbe.HTTPGet != nil {
		if container.StartupProbe.HTTPGet == nil || container.ReadinessProbe.HTTPGet == nil ||
			container.StartupProbe.HTTPGet.Path != container.ReadinessProbe.HTTPGet.Path {
			t.Errorf("startup %+v readiness %+v", container.StartupProbe.ProbeHandler, container.ReadinessProbe.ProbeHandler)
		}
		return
	}
	if container.StartupProbe.TCPSocket == nil || container.StartupProbe.TCPSocket.Port != container.ReadinessProbe.TCPSocket.Port {
		t.Errorf("startup %+v readiness %+v", container.StartupProbe.ProbeHandler, container.ReadinessProbe.ProbeHandler)
	}
}

func TestFastSwitchProbes_OffLeavesTheProbesAsTheyWere(t *testing.T) {
	container := renderWithFastProbes(t, true, false).Deployment.Spec.Template.Spec.Containers[0]
	if container.StartupProbe != nil || container.ReadinessProbe.PeriodSeconds != 10 {
		t.Errorf("flag off: %+v %+v", container.StartupProbe, container.ReadinessProbe)
	}
}

func TestFastSwitchProbes_AnAppWithoutADiskKeepsItsProbes(t *testing.T) {
	container := renderWithFastProbes(t, false, true).Deployment.Spec.Template.Spec.Containers[0]
	if container.StartupProbe != nil || container.ReadinessProbe.PeriodSeconds != 10 {
		t.Errorf("a rolling update never stops its old copy, so it needs no faster probe: %+v", container.ReadinessProbe)
	}
}

func TestFastSwitchProbes_TheConfigHashFollowsTheProbes(t *testing.T) {
	slow := renderWithFastProbes(t, true, false).Deployment.Spec.Template.Annotations[appConfigHashAnnotation]
	fast := renderWithFastProbes(t, true, true).Deployment.Spec.Template.Annotations[appConfigHashAnnotation]
	if slow == fast {
		t.Error("a changed probe is a changed pod: the hash must change so the pod is rolled")
	}
}

func TestFastSwitchProbes_TheStartupProbeUsesTheReadinessTimeout(t *testing.T) {
	container := renderWithFastProbes(t, true, true).Deployment.Spec.Template.Spec.Containers[0]
	if container.StartupProbe.TimeoutSeconds != container.ReadinessProbe.TimeoutSeconds || container.StartupProbe.TimeoutSeconds < 3 {
		t.Errorf("a health path that takes two seconds must pass: startup %d readiness %d",
			container.StartupProbe.TimeoutSeconds, container.ReadinessProbe.TimeoutSeconds)
	}
}

func TestFastSwitchProbes_ADiskAppDrainsBrieflyBeforeItStops(t *testing.T) {
	fast := renderWithFastProbes(t, true, true).Deployment.Spec.Template.Spec.Containers[0].Lifecycle
	if fast == nil || fast.PreStop == nil || fast.PreStop.Sleep == nil || fast.PreStop.Sleep.Seconds != 3 {
		t.Fatalf("requests already on their way need a few seconds: %+v", fast)
	}
	stock := renderWithFastProbes(t, true, false).Deployment.Spec.Template.Spec.Containers[0].Lifecycle
	if stock == nil || stock.PreStop.Sleep.Seconds != appDrainSeconds {
		t.Errorf("flag off: the stock drain stays: %+v", stock)
	}
}
