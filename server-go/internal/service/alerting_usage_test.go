package service

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func cpuReading(project string, cpu float64) *domain.DatabaseMetrics {
	return &domain.DatabaseMetrics{ProjectID: project, MetricsAvailable: true, CPUUsagePercent: &cpu}
}

func openProjectMetrics(alerts *AlertingService, project string) map[string]bool {
	open := map[string]bool{}
	for _, alert := range alerts.GetActiveAlertsForProject(project) {
		open[alert.Metric] = true
	}
	return open
}

// EXC-1144: one 1-minute spike must not raise an alert; five readings in a row over 90% do.
func TestCPUAlertNeedsFiveReadingsInARowOverNinety(t *testing.T) {
	alerts := NewAlertingService(t.TempDir())
	for i := 1; i <= 4; i++ {
		alerts.CheckMetrics(cpuReading("p1", 95))
		if open := openProjectMetrics(alerts, "p1"); open["cpuUsagePercent"] {
			t.Fatalf("raised after %d readings, want 5", i)
		}
	}
	alerts.CheckMetrics(cpuReading("p1", 95))
	if !openProjectMetrics(alerts, "p1")["cpuUsagePercent"] {
		t.Fatal("not raised after 5 readings in a row over 90%")
	}
}

func TestCPUAlertRunIsBrokenByAReadingAtOrUnderNinety(t *testing.T) {
	alerts := NewAlertingService(t.TempDir())
	for _, cpu := range []float64{95, 95, 95, 95, 90, 95, 95, 95, 95} {
		alerts.CheckMetrics(cpuReading("p1", cpu))
	}
	if openProjectMetrics(alerts, "p1")["cpuUsagePercent"] {
		t.Fatal("90% is not over 90%: the run was broken, so 4 readings after it must not raise")
	}
	alerts.CheckMetrics(cpuReading("p1", 95))
	if !openProjectMetrics(alerts, "p1")["cpuUsagePercent"] {
		t.Fatal("5 in a row after the break must raise")
	}
}

func TestCPUAlertClosesOnlyBelowEighty(t *testing.T) {
	alerts := NewAlertingService(t.TempDir())
	for i := 0; i < 5; i++ {
		alerts.CheckMetrics(cpuReading("p1", 99))
	}
	for _, cpu := range []float64{89, 85, 80, 95} {
		alerts.CheckMetrics(cpuReading("p1", cpu))
		if !openProjectMetrics(alerts, "p1")["cpuUsagePercent"] {
			t.Fatalf("closed at %.0f%%, must stay open until below 80%%", cpu)
		}
	}
	alerts.CheckMetrics(cpuReading("p1", 79.9))
	if openProjectMetrics(alerts, "p1")["cpuUsagePercent"] {
		t.Fatal("still open below 80%")
	}
}

func TestMemoryAlertHasItsOwnRunAndProjectsDoNotShareOne(t *testing.T) {
	alerts := NewAlertingService(t.TempDir())
	mem := func(project string, v float64) *domain.DatabaseMetrics {
		return &domain.DatabaseMetrics{ProjectID: project, MetricsAvailable: true, MemoryUsagePercent: &v, CPUUsagePercent: float64Ptr(10)}
	}
	for i := 0; i < 4; i++ {
		alerts.CheckMetrics(mem("p1", 95))
		alerts.CheckMetrics(mem("p2", 95))
	}
	alerts.CheckMetrics(mem("p1", 95))
	if !openProjectMetrics(alerts, "p1")["memoryUsagePercent"] || openProjectMetrics(alerts, "p2")["memoryUsagePercent"] {
		t.Fatalf("p1 %v p2 %v: only p1 has 5 readings", openProjectMetrics(alerts, "p1"), openProjectMetrics(alerts, "p2"))
	}
}

func TestAReadingThatCouldNotBeTakenNeitherCountsNorBreaksTheRun(t *testing.T) {
	alerts := NewAlertingService(t.TempDir())
	for i := 0; i < 4; i++ {
		alerts.CheckMetrics(cpuReading("p1", 95))
	}
	alerts.CheckMetrics(&domain.DatabaseMetrics{ProjectID: "p1", MetricsAvailable: false})
	alerts.CheckMetrics(&domain.DatabaseMetrics{ProjectID: "p1", MetricsAvailable: true})
	if openProjectMetrics(alerts, "p1")["cpuUsagePercent"] {
		t.Fatal("unreadable readings must not count as high")
	}
	alerts.CheckMetrics(cpuReading("p1", 95))
	if !openProjectMetrics(alerts, "p1")["cpuUsagePercent"] {
		t.Fatal("the fifth real reading must raise")
	}
}

func connReading(project string, percent float64) *domain.DatabaseMetrics {
	return &domain.DatabaseMetrics{ProjectID: project, MetricsAvailable: true, ConnectionsUsedPercent: &percent}
}

func TestConnectionsAlertNeedsThreeReadingsInARowAtNinety(t *testing.T) {
	alerts := NewAlertingService(t.TempDir())
	alerts.CheckMetrics(connReading("p1", 90))
	alerts.CheckMetrics(connReading("p1", 95))
	if openProjectMetrics(alerts, "p1")["connectionsUsagePercent"] {
		t.Fatal("raised after 2 readings")
	}
	alerts.CheckMetrics(connReading("p1", 89.9))
	alerts.CheckMetrics(connReading("p1", 90))
	alerts.CheckMetrics(connReading("p1", 90))
	if openProjectMetrics(alerts, "p1")["connectionsUsagePercent"] {
		t.Fatal("89.9% broke the run")
	}
	alerts.CheckMetrics(connReading("p1", 100))
	open := alerts.GetActiveAlertsForProject("p1")
	if len(open) != 1 || open[0].Metric != "connectionsUsagePercent" {
		t.Fatalf("open = %+v, want the connections alert", open)
	}
}

func TestConnectionsAlertClosesBelowEightyAndNotBefore(t *testing.T) {
	alerts := NewAlertingService(t.TempDir())
	for i := 0; i < 3; i++ {
		alerts.CheckMetrics(connReading("p1", 92))
	}
	for _, percent := range []float64{85, 80, 79.9} {
		alerts.CheckMetrics(connReading("p1", percent))
		want := percent >= 80
		if got := openProjectMetrics(alerts, "p1")["connectionsUsagePercent"]; got != want {
			t.Fatalf("at %.1f%% open = %v, want %v", percent, got, want)
		}
	}
}

func TestConnectionsReadThatIsUnavailableDoesNotCloseTheAlertNorRaiseOne(t *testing.T) {
	alerts := NewAlertingService(t.TempDir())
	blind := &domain.DatabaseMetrics{ProjectID: "p1", MetricsAvailable: true, ConnectionsUnavailableReason: stringPtr("full")}
	alerts.CheckMetrics(blind)
	alerts.CheckMetrics(blind)
	alerts.CheckMetrics(blind)
	if len(alerts.GetActiveAlertsForProject("p1")) != 0 {
		t.Fatal("an unavailable reading raised an alert")
	}
	for i := 0; i < 3; i++ {
		alerts.CheckMetrics(connReading("p1", 95))
	}
	alerts.CheckMetrics(blind)
	if !openProjectMetrics(alerts, "p1")["connectionsUsagePercent"] {
		t.Fatal("a blind reading closed the alert")
	}
}

func stringPtr(s string) *string { return &s }
