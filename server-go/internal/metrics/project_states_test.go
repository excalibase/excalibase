package metrics

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

// scrapeStates reads the family as a scrape of c would: state to value.
func scrapeStates(t *testing.T, c prometheus.Collector) map[string]float64 {
	t.Helper()
	registry := prometheus.NewPedanticRegistry()
	registry.MustRegister(c)
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, family := range families {
		if family.GetName() != "excalibase_project_state_oldest_age_seconds" || family.GetType() != dto.MetricType_GAUGE {
			t.Fatalf("unexpected family %s", family.GetName())
		}
		for _, sample := range family.GetMetric() {
			labels := sample.GetLabel()
			if len(labels) != 1 || labels[0].GetName() != "state" {
				t.Fatalf("labels = %v, want state only", labels)
			}
			got[labels[0].GetValue()] = sample.GetGauge().GetValue()
		}
	}
	return got
}

func TestProjectStateAges_AbsentUntilFirstRead(t *testing.T) {
	ages := newProjectStateAges(time.Now)
	if got := scrapeStates(t, ages); len(got) != 0 {
		t.Fatalf("before any read = %v, want no series: unread is not 0", got)
	}
}

func TestProjectStateAges_EveryStateWithZeroWhenNone(t *testing.T) {
	ages := newProjectStateAges(time.Now)
	ages.set(map[string]float64{"deleting": 4000, "ACTIVE": 9}, time.Minute)
	want := map[string]float64{
		"creating": 0, "creating_replica": 0, "restoring": 0, "restore_interrupted": 0, "deleting": 4000,
	}
	got := scrapeStates(t, ages)
	if len(got) != len(want) {
		t.Fatalf("states = %v, want %v", got, want)
	}
	for state, value := range want {
		if got[state] != value {
			t.Errorf("%s = %v, want %v", state, got[state], value)
		}
	}
}

func TestProjectStateAges_AbsentOnceTheReadIsStale(t *testing.T) {
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	ages := newProjectStateAges(func() time.Time { return now })
	ages.set(map[string]float64{"creating": 12}, time.Minute)

	now = now.Add(time.Minute)
	if got := scrapeStates(t, ages); got["creating"] != 12 {
		t.Fatalf("within its life = %v, want the last read", got)
	}
	now = now.Add(time.Second)
	if got := scrapeStates(t, ages); len(got) != 0 {
		t.Fatalf("stale = %v, want no series", got)
	}
}
