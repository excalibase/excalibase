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
	known map[string]Database
	err   error
}

func (d fakeDirectory) DatabasesByNamespace(_ context.Context, namespaces []string) (map[string]Database, error) {
	if d.err != nil {
		return nil, d.err
	}
	out := map[string]Database{}
	for _, ns := range namespaces {
		if db, ok := d.known[ns]; ok {
			out[ns] = db
		}
	}
	return out, nil
}

func sample(ns, src string, value float64) Sample {
	return Sample{Labels: map[string]string{"namespace": ns, "src": src}, Value: value}
}

func dir() fakeDirectory {
	return fakeDirectory{known: map[string]Database{
		"a-proj-1": {ProjectID: "p1", Name: "alpha", OrgID: "o1", OrgName: "Org One"},
		"b-proj-2": {ProjectID: "p2", Name: "beta", OrgID: "o2", OrgName: "Org Two"},
		"c-proj-3": {ProjectID: "p3", Name: "gamma", OrgID: "o3", OrgName: "Org Three"},
		"d-proj-4": {ProjectID: "p4", Name: "delta", OrgID: "o4", OrgName: "Org Four"},
	}}
}

func newService(reader *fakeReader, d fakeDirectory) *Service {
	return &Service{Reader: reader, Directory: d, Now: func() time.Time { return time.Unix(1_700_000_000, 0) }}
}

func TestReport_GroupsEachSignalPerDatabaseAndAddress(t *testing.T) {
	reader := &fakeReader{hubbleCnt: 5, byQuery: map[string][]Sample{
		"verdict":                        {sample("a-proj-1", "203.0.113.9", 40)},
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
	reader := &fakeReader{byQuery: map[string][]Sample{"verdict": {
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
	report, err := newService(&fakeReader{byQuery: map[string][]Sample{"verdict": samples}}, dir()).Report(context.Background(), Window1h)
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
	reader := &fakeReader{byQuery: map[string][]Sample{"verdict": {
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
	if report.UnmappedNamespaces != 1 {
		t.Errorf("unmapped = %d, want 1", report.UnmappedNamespaces)
	}
}

func TestReport_NoDataSourceWhenReaderIsAbsent(t *testing.T) {
	svc := &Service{Directory: dir(), Now: time.Now}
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
	reader := &fakeReader{byQuery: map[string][]Sample{"verdict": {sample("a-proj-1", "203.0.113.9", 1)}}}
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
