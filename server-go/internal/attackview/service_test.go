package attackview

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

type fakeReader struct {
	byQuery   map[string][]Sample
	queries   []string
	failWith  error
	hubbleCnt int64
}

func (f *fakeReader) InstantVector(_ context.Context, query string, _ int64) ([]Sample, error) {
	f.queries = append(f.queries, query)
	if f.failWith != nil {
		return nil, f.failWith
	}
	for needle, samples := range f.byQuery {
		if strings.Contains(query, needle) {
			return samples, nil
		}
	}
	return nil, nil
}

func (f *fakeReader) CountLines(context.Context, string, int64, int64) (int64, error) {
	return f.hubbleCnt, f.failWith
}

type fakeDirectory struct {
	known map[string][]Database
	err   error
}

func (d fakeDirectory) DatabasesByNamespace(_ context.Context, namespaces []string) (map[string][]Database, error) {
	if d.err != nil {
		return nil, d.err
	}
	out := map[string][]Database{}
	for _, ns := range namespaces {
		if dbs, ok := d.known[ns]; ok {
			out[ns] = dbs
		}
	}
	return out, nil
}

// sample names the cluster the way a flow's destination labels or a log stream does.
func sample(ns, src string, value float64) Sample {
	return Sample{Labels: map[string]string{"namespace": ns, "src": src, labelPostgresCluster: clusterOf(ns)}, Value: value}
}

func clusterOf(ns string) string { return "p" + ns[strings.Index(ns, "proj-")+5:] + "-postgres" }

func clusterName(database Database) string {
	if database.MySQL {
		return database.ProjectID + "-mysql"
	}
	return database.ProjectID + "-postgres"
}

func dir() fakeDirectory {
	return fakeDirectory{known: map[string][]Database{
		"a-proj-1": {{ProjectID: "p1", Name: "alpha", OrgID: "o1", OrgName: "Org One"}},
		"b-proj-2": {{ProjectID: "p2", Name: "beta", OrgID: "o2", OrgName: "Org Two"}},
		"c-proj-3": {{ProjectID: "p3", Name: "gamma", OrgID: "o3", OrgName: "Org Three"}},
		"d-proj-4": {{ProjectID: "p4", Name: "delta", OrgID: "o4", OrgName: "Org Four"}},
	}}
}

func newService(reader *fakeReader, d fakeDirectory) *Service {
	return &Service{Reader: reader, Directory: d, ClusterOf: clusterName, Now: func() time.Time { return time.Unix(1_700_000_000, 0) }}
}

func TestReport_GroupsEachSignalPerDatabaseAndAddress(t *testing.T) {
	reader := &fakeReader{hubbleCnt: 5, byQuery: map[string][]Sample{
		"verdict=~":                      {sample("a-proj-1", "203.0.113.9", 40)},
		"flags.SYN":                      {sample("a-proj-1", "203.0.113.9", 7)},
		"password authentication failed": {sample("a-proj-1", "203.0.113.9", 3), sample("b-proj-2", "198.51.100.4", 2)},
		"Access denied":                  {sample("b-proj-2", "198.51.100.4", 5)},
	}}
	report, err := newService(reader, dir()).Report(context.Background(), Window1h)
	if err != nil {
		t.Fatal(err)
	}
	if report.Mode != ModeCluster || report.Window != "1h" || !report.Sources.HubbleFlows {
		t.Fatalf("unexpected header: %+v", report)
	}
	if len(report.Databases) != 2 {
		t.Fatalf("databases = %d, want 2", len(report.Databases))
	}
	first := report.Databases[0]
	if first.ProjectID != "p1" || first.Name != "alpha" || first.Org.Name != "Org One" {
		t.Errorf("first = %+v", first)
	}
	want := Source{Address: "203.0.113.9", DroppedFlows: 40, SynFlows: 7, FailedLogins: 3}
	if first.Sources[0] != want {
		t.Errorf("source = %+v, want %+v", first.Sources[0], want)
	}
	second := report.Databases[1]
	if second.Sources[0].FailedLogins != 7 {
		t.Errorf("postgres and mysql failures should add up, got %+v", second.Sources[0])
	}
}

func TestReport_SharedSourceNeedsThreeDatabases(t *testing.T) {
	reader := &fakeReader{byQuery: map[string][]Sample{"verdict=~": {
		sample("a-proj-1", "203.0.113.9", 1), sample("b-proj-2", "203.0.113.9", 1),
		sample("c-proj-3", "203.0.113.9", 1), sample("a-proj-1", "198.51.100.4", 1), sample("b-proj-2", "198.51.100.4", 1),
	}}}
	report, err := newService(reader, dir()).Report(context.Background(), Window24h)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.SharedSources) != 1 || report.SharedSources[0].Address != "203.0.113.9" || report.SharedSources[0].Databases != 3 {
		t.Fatalf("shared = %+v", report.SharedSources)
	}
}

func TestReport_CapsSourcesPerDatabaseButStillCountsThemForSharing(t *testing.T) {
	var samples []Sample
	for i := 1; i <= 30; i++ {
		samples = append(samples, sample("a-proj-1", "203.0.113."+strconv.Itoa(i), float64(100-i)))
	}
	samples = append(samples, sample("b-proj-2", "203.0.113.30", 1), sample("c-proj-3", "203.0.113.30", 1))
	report, err := newService(&fakeReader{byQuery: map[string][]Sample{"verdict=~": samples}}, dir()).Report(context.Background(), Window1h)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(report.Databases[0].Sources); got != MaxSourcesPerDatabase {
		t.Fatalf("sources = %d, want %d", got, MaxSourcesPerDatabase)
	}
	if report.Databases[0].Sources[0].Address != "203.0.113.1" {
		t.Errorf("busiest first, got %s", report.Databases[0].Sources[0].Address)
	}
	if len(report.SharedSources) != 1 || report.SharedSources[0].Address != "203.0.113.30" {
		t.Errorf("an address cut from the top 20 still counts: %+v", report.SharedSources)
	}
}

func TestReport_DropsAddressesThatAreNotIPsAndUnknownNamespaces(t *testing.T) {
	reader := &fakeReader{byQuery: map[string][]Sample{"verdict=~": {
		sample("a-proj-1", "<script>alert(1)</script>", 9), sample("a-proj-1", "", 9),
		sample("z-proj-9", "203.0.113.9", 9), sample("a-proj-1", "2001:db8::1", 2),
	}}}
	report, err := newService(reader, dir()).Report(context.Background(), Window1h)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Databases) != 1 || len(report.Databases[0].Sources) != 1 || report.Databases[0].Sources[0].Address != "2001:db8::1" {
		t.Fatalf("report = %+v", report.Databases)
	}
	if report.UnattributedSeries != 1 {
		t.Errorf("unattributed = %d, want 1 (the unknown namespace)", report.UnattributedSeries)
	}
}

func TestReport_NoDataSourceWhenReaderIsAbsent(t *testing.T) {
	svc := &Service{Directory: dir(), ClusterOf: clusterName, Now: time.Now}
	_, err := svc.Report(context.Background(), Window1h)
	if !errors.Is(err, ErrNoDataSource) {
		t.Fatalf("err = %v, want ErrNoDataSource", err)
	}
}

func TestReport_LokiFailureIsAnErrorNotAnEmptyList(t *testing.T) {
	_, err := newService(&fakeReader{failWith: errors.New("loki answered 500")}, dir()).Report(context.Background(), Window1h)
	if !errors.Is(err, ErrSourceFailed) {
		t.Fatalf("err = %v, want ErrSourceFailed", err)
	}
}

func TestReport_DirectoryFailureIsAnError(t *testing.T) {
	reader := &fakeReader{byQuery: map[string][]Sample{"verdict=~": {sample("a-proj-1", "203.0.113.9", 1)}}}
	if _, err := newService(reader, fakeDirectory{err: errors.New("db down")}).Report(context.Background(), Window1h); err == nil {
		t.Fatal("want an error")
	}
}

func TestReport_SingleHostAnswersHostOnlyWithAReason(t *testing.T) {
	reader := &fakeReader{}
	svc := newService(reader, dir())
	svc.SingleHost = true
	report, err := svc.Report(context.Background(), Window1h)
	if err != nil {
		t.Fatal(err)
	}
	if report.Mode != ModeHostOnly || report.Reason == "" || len(reader.queries) != 0 {
		t.Fatalf("report = %+v, queries = %v", report, reader.queries)
	}
	if report.Databases == nil || report.SharedSources == nil {
		t.Error("lists must be empty arrays, not null")
	}
}

func TestReport_QueriesAreFixedAndCarryOnlyTheWindowFromTheEnum(t *testing.T) {
	reader := &fakeReader{}
	if _, err := newService(reader, dir()).Report(context.Background(), Window24h); err != nil {
		t.Fatal(err)
	}
	if len(reader.queries) != 4 {
		t.Fatalf("queries = %d, want 4", len(reader.queries))
	}
	for _, query := range reader.queries {
		if !strings.Contains(query, "[24h]") || !strings.Contains(query, `.+-proj-.+`) {
			t.Errorf("query not scoped to project namespaces and the window: %s", query)
		}
	}
}

func TestParseWindow(t *testing.T) {
	for raw, want := range map[string]Window{"1h": Window1h, "24h": Window24h} {
		got, err := ParseWindow(raw)
		if err != nil || got != want {
			t.Errorf("ParseWindow(%q) = %v, %v", raw, got, err)
		}
	}
	for _, bad := range []string{"", "7d", "1H", "1h]) or vector(1", " 1h", "0"} {
		if _, err := ParseWindow(bad); !errors.Is(err, ErrInvalidWindow) {
			t.Errorf("ParseWindow(%q) err = %v", bad, err)
		}
	}
}

func TestReport_SaysWhenTheFlowStreamIsSilent(t *testing.T) {
	report, err := newService(&fakeReader{hubbleCnt: 0}, dir()).Report(context.Background(), Window1h)
	if err != nil {
		t.Fatal(err)
	}
	if report.Sources.HubbleFlows {
		t.Error("no flow line in 24 hours must not read as a quiet network")
	}
}

// Two databases share one namespace: each flow lands on the one its cluster names.
func TestReport_TwoDatabasesInOneNamespaceAreToldApartByCluster(t *testing.T) {
	shared := fakeDirectory{known: map[string][]Database{"a-proj-1": {
		{ProjectID: "p1", Name: "alpha"}, {ProjectID: "p2", Name: "beta"}, {ProjectID: "p3", Name: "mine", MySQL: true},
	}}}
	reader := &fakeReader{byQuery: map[string][]Sample{
		"verdict=~": {
			{Labels: map[string]string{"namespace": "a-proj-1", "src": "203.0.113.9", labelPostgresCluster: "p1-postgres"}, Value: 5},
			{Labels: map[string]string{"namespace": "a-proj-1", "src": "203.0.113.9", labelPostgresCluster: "p2-postgres"}, Value: 2},
		},
		"Access denied": {{Labels: map[string]string{"namespace": "a-proj-1", "src": "198.51.100.4", labelMySQLCluster: "p3-mysql"}, Value: 4}},
	}}
	report, err := newService(reader, shared).Report(context.Background(), Window1h)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Source{}
	for _, database := range report.Databases {
		got[database.ProjectID] = database.Sources[0]
	}
	if len(got) != 3 || got["p1"].DroppedFlows != 5 || got["p2"].DroppedFlows != 2 || got["p3"].FailedLogins != 4 {
		t.Fatalf("got %+v", got)
	}
	if report.UnattributedSeries != 0 {
		t.Errorf("unattributed = %d", report.UnattributedSeries)
	}
}

// A flow that names no cluster, a cluster no database has, or two databases'
// clusters is never given to a database, whatever its namespace holds.
func TestReport_AmbiguousFlowsAreCountedUnattributedAndShownUnderNoDatabase(t *testing.T) {
	shared := fakeDirectory{known: map[string][]Database{"a-proj-1": {{ProjectID: "p1", Name: "alpha"}, {ProjectID: "p2", Name: "beta"}}}}
	flow := func(labels map[string]string) Sample {
		labels["namespace"], labels["src"] = "a-proj-1", "203.0.113.9"
		return Sample{Labels: labels, Value: 9}
	}
	reader := &fakeReader{byQuery: map[string][]Sample{"verdict=~": {
		flow(map[string]string{}),
		flow(map[string]string{labelPostgresCluster: "ghost-postgres"}),
		flow(map[string]string{labelPostgresCluster: "p1-postgres", labelMySQLCluster: "p2-postgres"}),
	}}}
	report, err := newService(reader, shared).Report(context.Background(), Window1h)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Databases) != 0 || report.UnattributedSeries != 3 {
		t.Fatalf("databases %+v unattributed %d, want none and 3", report.Databases, report.UnattributedSeries)
	}
}

// A pod carrying both cluster labels is fine while only one of them is a database here.
func TestReport_OneKnownClusterAmongTwoLabelsStillAttributes(t *testing.T) {
	reader := &fakeReader{byQuery: map[string][]Sample{"verdict=~": {
		{Labels: map[string]string{"namespace": "a-proj-1", "src": "203.0.113.9", labelPostgresCluster: "p1-postgres", labelMySQLCluster: "other"}, Value: 1},
	}}}
	report, err := newService(reader, dir()).Report(context.Background(), Window1h)
	if err != nil || len(report.Databases) != 1 || report.UnattributedSeries != 0 {
		t.Fatalf("report %+v err %v", report, err)
	}
}

// The query text is the guard against forged log lines and double counting:
// real Loki checks what it matches, this pins that the guards stay in it.
func TestQueries_CarryTheirGuards(t *testing.T) {
	all := ""
	for _, signal := range signals(Window1h) {
		all += signal.query + "\n"
	}
	for _, guard := range []string{
		`sqlstate="28P01"`,
		`.*@'(?P<src>[^']+)' [(]using password: (YES|NO)[)]`,
		`ack!="true"`,
		`verdict!~"DROPPED|ERROR"`,
	} {
		if !strings.Contains(all, guard) {
			t.Errorf("queries lack %s", guard)
		}
	}
}
