package warmpool

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/platformsql"
)

type fakeExec struct {
	out       string
	err       error
	namespace string
	pod, ctr  string
	cmd       []string
}

func (f *fakeExec) ExecInPod(_ context.Context, namespace, pod, container string, cmd []string) (string, error) {
	f.namespace, f.pod, f.ctr, f.cmd = namespace, pod, container, cmd
	return f.out, f.err
}

const sampleOut = `c|1765587600123|4200|0
s|1765586400000|1765587590000|idle|h|c
s|1765584000000|1765584000500|active|w|p
s|1765587500000|1765587600000|idle in transaction|w|c
`

func TestKubeActivity_ReadsTheSampleAsPostgresOverThePodsSocket(t *testing.T) {
	exec := &fakeExec{out: sampleOut}
	sample, err := NewKubeActivity(exec).Sample(context.Background(), "ns", "db-1")
	if err != nil {
		t.Fatal(err)
	}
	if exec.namespace != "ns" || exec.pod != "db-1" || exec.ctr != postgresContainer {
		t.Fatalf("exec in %s/%s/%s", exec.namespace, exec.pod, exec.ctr)
	}
	if len(exec.cmd) != 3 || exec.cmd[0] != "sh" || exec.cmd[1] != "-c" {
		t.Fatalf("command %v", exec.cmd)
	}
	script := exec.cmd[2]
	if !strings.Contains(script, "-U postgres") || !strings.Contains(script, "search_path=pg_catalog,pg_temp") || !strings.Contains(script, activitySQL) {
		t.Fatalf("the sampler no longer runs the pinned activity query: %s", script)
	}
	if !sample.At.Equal(time.UnixMilli(1765587600123)) || sample.Calls != 4200 || sample.StatsReset != 0 {
		t.Fatalf("counters %+v", sample)
	}
	want := []Backend{
		{Started: time.UnixMilli(1765586400000), Changed: time.UnixMilli(1765587590000), State: "idle"},
		{Started: time.UnixMilli(1765584000000), Changed: time.UnixMilli(1765584000500), State: "active", Work: true, Platform: true},
		{Started: time.UnixMilli(1765587500000), Changed: time.UnixMilli(1765587600000), State: "idle in transaction", Work: true},
	}
	if !slices.EqualFunc(sample.Backends, want, func(a, b Backend) bool {
		return a.Started.Equal(b.Started) && a.Changed.Equal(b.Changed) && a.State == b.State && a.Work == b.Work && a.Platform == b.Platform
	}) {
		t.Fatalf("backends %+v", sample.Backends)
	}
}

// Anything the detector cannot read is an error, never an idle reading.
func TestKubeActivity_RefusesWhatItCannotRead(t *testing.T) {
	for name, out := range map[string]string{
		"no counters":       "s|1|2|idle|h|c\n",
		"two counter lines": "c|1|2|0\nc|1|2|0\n",
		"a bad number":      "c|1|x|0\n",
		"a short session":   "c|1|2|0\ns|1|2|idle\n",
		"an unknown line":   "c|1|2|0\nq|1\n",
		"a bad flag":        "c|1|2|0\ns|1|2|idle|z|c\n",
	} {
		if _, err := NewKubeActivity(&fakeExec{out: out}).Sample(context.Background(), "ns", "db-1"); err == nil {
			t.Errorf("%s: read as a sample", name)
		}
	}
	failed := errors.New("exec refused")
	if _, err := NewKubeActivity(&fakeExec{err: failed}).Sample(context.Background(), "ns", "db-1"); !errors.Is(err, failed) {
		t.Errorf("exec error: %v", err)
	}
}

// The query is one plain literal (no string building) and leaves the platform's
// own database out.
func TestActivitySQL_ReadsOnlyTheAppDatabases(t *testing.T) {
	if strings.Count(activitySQL, "d.datname <> 'postgres'") != 2 {
		t.Fatal("the query does not leave the postgres database out of both parts")
	}
}

// The roles whose work never keeps a database awake are written into the query
// itself, in both the statement count and the session list. Each is named here
// so dropping one fails a test:
//   - postgres: the operator's instance manager and the platform's sampler.
//   - streaming_replica: CNPG's replication client.
//   - cnpg_metrics_exporter: CNPG's exporter (CNPG 1.30 monitoring docs: every
//     scrape query runs as this role), about 30 statements a minute per database.
//   - cdc_watcher, excalibase_scheduler: the platform's own roles.
//
// cnpg_pooler_pgbouncer is not listed: CNPG 1.30's pooling docs say it only
// connects to the postgres database (the auth_query lookup), which the query
// already leaves out.
func TestActivitySQL_LeavesThePlatformsRolesOut(t *testing.T) {
	roles := []string{"postgres", "streaming_replica", "cnpg_metrics_exporter", "cdc_watcher", "excalibase_scheduler"}
	quoted := make([]string, len(roles))
	for i, role := range roles {
		quoted[i] = "'" + role + "'"
	}
	list := "NOT IN (" + strings.Join(quoted, ", ") + ")"
	if strings.Count(activitySQL, list) != 2 {
		t.Fatalf("the roles %v are not left out of both the statement count and the session list", roles)
	}
}

// The housekeeping tests strip the marker the platform puts in its statements;
// the pattern must be the marker itself, not a copy that drifted.
func TestActivitySQLStripsExactlyThePlatformMarker(t *testing.T) {
	pattern := regexp.MustCompile(markerPattern)
	for text, want := range map[string]string{
		"SELECT " + platformsql.Marker + " 1": "SELECT 1",
		"SELECT 1":                            "SELECT 1",
	} {
		if got := pattern.ReplaceAllString(text, ""); got != want {
			t.Errorf("%q -> %q, want %q", text, got, want)
		}
	}
	if !strings.Contains(activitySQL, "regexp_replace(q.query,") || !strings.Contains(activitySQL, "regexp_replace(a.query,") {
		t.Error("a housekeeping test reads the text with the marker still in it")
	}
}
