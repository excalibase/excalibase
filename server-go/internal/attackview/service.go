// Package attackview answers who is hitting which database, from Hubble flows
// and failed database logins in Loki (EXC-924). It reads; it never blocks.
package attackview

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"time"
)

type Window string

const (
	Window1h  Window = "1h"
	Window24h Window = "24h"
)

type Mode string

const (
	ModeCluster  Mode = "cluster"
	ModeHostOnly Mode = "host-only"
)

const (
	// MaxSourcesPerDatabase bounds one database's address list.
	MaxSourcesPerDatabase = 20
	// SharedSourceMinDatabases is how many databases one address must hit to be shared.
	SharedSourceMinDatabases = 3

	hostOnlyReason = "this install is a single host: there is no Hubble and no public database port, so there is nothing to attack from outside"
	hubbleSelector = `{job="hubble-flows"}`
)

var (
	ErrInvalidWindow = errors.New("window must be 1h or 24h")
	ErrNoDataSource  = errors.New("no data source: LOKI_URL is not set, so no flows or database logs can be read")
	ErrSourceFailed  = errors.New("the log store did not answer")
)

// ParseWindow accepts only the enum, never free text.
func ParseWindow(raw string) (Window, error) {
	switch Window(raw) {
	case Window1h, Window24h:
		return Window(raw), nil
	}
	return "", ErrInvalidWindow
}

// WindowOf is a window of a given length, for a caller inside the platform; the
// admin route still takes only ParseWindow's two.
func WindowOf(span time.Duration) Window {
	return Window(strconv.FormatInt(int64(span/time.Second), 10) + "s")
}

func (w Window) duration() time.Duration {
	if w == Window24h {
		return 24 * time.Hour
	}
	if span, err := time.ParseDuration(string(w)); err == nil && span > 0 {
		return span
	}
	return time.Hour
}

// Sample is one series of a Loki instant vector.
type Sample struct {
	Labels map[string]string
	Value  float64
}

// Reader is the part of Loki this view reads.
type Reader interface {
	InstantVector(ctx context.Context, query string, atNS int64) ([]Sample, error)
	CountLines(ctx context.Context, selector string, fromNS, toNS int64) (int64, error)
}

// Database is what a project namespace stands for.
type Database struct {
	// MySQL says which cluster naming the database's workloads follow.
	MySQL bool
	// DocumentDB marks a DocumentDB project: its database logs carry no login
	// failure a ban may act on, so only its connection flood counts.
	DocumentDB bool
	ProjectID  string
	Name       string
	OrgID      string
	OrgName    string
}

// Directory lists the live databases of each project namespace; a namespace it
// does not know is left out of the answer.
type Directory interface {
	DatabasesByNamespace(ctx context.Context, namespaces []string) (map[string][]Database, error)
	// DatabasesByPort names the one database holding each public port; the
	// allocator keeps ports unique. A port is answered only if its holder has not
	// touched the endpoint since heldSince, so it held the port for the whole
	// window: a flow line can outlive a port that was freed and issued again. A
	// port nobody holds that long is absent.
	DatabasesByPort(ctx context.Context, ports []int, heldSince time.Time) (map[int]Database, error)
}

type Service struct {
	Reader    Reader
	Directory Directory
	// ClusterOf names the workload cluster a database's pods carry, as provisioning names it.
	ClusterOf func(Database) string
	// EdgeAddresses are the IPs database public ports answer on. A drop at the
	// public edge is credited to a port's holder only when addressed to one of
	// them: the NodePort range overlaps the database ports. None: none credited.
	EdgeAddresses []netip.Addr
	SingleHost    bool
	Now           func() time.Time
}

type OrgRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type Source struct {
	Address      string `json:"address"`
	DroppedFlows int64  `json:"droppedFlows"`
	SynFlows     int64  `json:"synFlows"`
	FailedLogins int64  `json:"failedLogins"`
}

func (s Source) total() int64 { return s.DroppedFlows + s.SynFlows + s.FailedLogins }

type DatabaseView struct {
	ProjectID string `json:"projectId"`
	Name      string `json:"name"`
	Org       OrgRef `json:"org"`
	// DocumentDB is for the platform's own detector; the console does not show it.
	DocumentDB bool     `json:"-"`
	Sources    []Source `json:"sources"`
	// ActiveBans is filled from the ban store once EXC-923 merges. Until then it is never set.
	ActiveBans []string `json:"activeBans,omitempty"`
}

type SharedSource struct {
	Address   string   `json:"address"`
	Databases int      `json:"databases"`
	ProjectID []string `json:"projectIds"`
}

type SourceStatus struct {
	// HubbleFlows is false when the flow stream has no line in the last 24 hours:
	// the exporter is not shipping, which is not the same as a quiet network.
	HubbleFlows bool `json:"hubbleFlows"`
}

type Report struct {
	Mode          Mode           `json:"mode"`
	Reason        string         `json:"reason,omitempty"`
	Window        string         `json:"window"`
	GeneratedAt   time.Time      `json:"generatedAt"`
	Sources       SourceStatus   `json:"sources"`
	Databases     []DatabaseView `json:"databases"`
	SharedSources []SharedSource `json:"sharedSources"`
	// UnattributedSeries counts address rows that could not be tied to exactly
	// one database (a namespace holds several, or the flow named none). They
	// appear under no database.
	UnattributedSeries int `json:"unattributedSeries"`
}

func (s *Service) Report(ctx context.Context, window Window) (*Report, error) {
	return s.report(ctx, window, 24*time.Hour)
}

// ReportFor is the report of the last span, for the platform's own detector: it
// asks often, so it counts flow lines over the span only, not over a day.
func (s *Service) ReportFor(ctx context.Context, span time.Duration) (*Report, error) {
	return s.report(ctx, WindowOf(span), span)
}

// report counts flowLookback of flow lines to tell a silent exporter from a quiet network.
func (s *Service) report(ctx context.Context, window Window, flowLookback time.Duration) (*Report, error) {
	now := s.Now()
	report := &Report{Mode: ModeCluster, Window: string(window), GeneratedAt: now.UTC(), Databases: []DatabaseView{}, SharedSources: []SharedSource{}}
	if s.SingleHost {
		report.Mode, report.Reason = ModeHostOnly, hostOnlyReason
		return report, nil
	}
	if s.Reader == nil {
		return nil, ErrNoDataSource
	}
	found, err := s.collect(ctx, window, now)
	if err != nil {
		return nil, err
	}
	known, err := s.known(ctx, found)
	if err != nil {
		return nil, err
	}
	held, err := s.heldPorts(ctx, found, now.Add(-window.duration()))
	if err != nil {
		return nil, err
	}
	attributed, unattributed := s.attribute(found, known, held)
	report.UnattributedSeries = unattributed
	report.Databases, report.SharedSources = assemble(attributed)
	flows, err := s.Reader.CountLines(ctx, hubbleSelector, now.Add(-flowLookback).UnixNano(), now.UnixNano())
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSourceFailed, err)
	}
	report.Sources.HubbleFlows = flows > 0
	return report, nil
}

// series is one address's count in one namespace, with the database workloads
// (clusters) the flow or log line named.
type series struct {
	namespace string
	// port is the public port of a drop at the edge, which has no namespace; 0 otherwise.
	port     int
	edge     netip.Addr
	address  string
	clusters []string
	count    int64
	bump     func(*Source, int64)
}

func (s *Service) collect(ctx context.Context, window Window, now time.Time) ([]series, error) {
	var found []series
	for _, signal := range signals(window) {
		samples, err := s.Reader.InstantVector(ctx, signal.query, now.UnixNano())
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrSourceFailed, err)
		}
		for _, sample := range samples {
			if entry, ok := seriesOf(sample, signal.bump); ok {
				found = append(found, entry)
			}
		}
	}
	return found, nil
}

func seriesOf(sample Sample, bump func(*Source, int64)) (series, bool) {
	namespace := sample.Labels["namespace"]
	parsed, err := netip.ParseAddr(sample.Labels["src"])
	if err != nil {
		return series{}, false
	}
	entry := series{namespace: namespace, address: parsed.String(), count: int64(sample.Value), bump: bump}
	if raw, isPort := sample.Labels[labelPort]; isPort {
		port, err := strconv.Atoi(raw)
		if err != nil || port < 1 || port > 65535 {
			return series{}, false
		}
		entry.port = port
		// An unreadable destination stays the zero Addr, which is no edge address.
		entry.edge, _ = netip.ParseAddr(sample.Labels[labelDestination])
		return entry, true
	}
	if namespace == "" {
		return series{}, false
	}
	for _, label := range []string{labelPostgresCluster, labelMySQLCluster} {
		if cluster := sample.Labels[label]; cluster != "" {
			entry.clusters = append(entry.clusters, cluster)
		}
	}
	return entry, true
}

func (s *Service) known(ctx context.Context, found []series) (map[string][]Database, error) {
	seen := map[string]bool{}
	var namespaces []string
	for _, entry := range found {
		if entry.port == 0 && !seen[entry.namespace] {
			seen[entry.namespace] = true
			namespaces = append(namespaces, entry.namespace)
		}
	}
	if len(namespaces) == 0 {
		return map[string][]Database{}, nil
	}
	sort.Strings(namespaces)
	return s.Directory.DatabasesByNamespace(ctx, namespaces)
}

func (s *Service) heldPorts(ctx context.Context, found []series, since time.Time) (map[int]Database, error) {
	seen := map[int]bool{}
	var ports []int
	for _, entry := range found {
		if entry.port != 0 && !seen[entry.port] {
			seen[entry.port] = true
			ports = append(ports, entry.port)
		}
	}
	if len(ports) == 0 {
		return map[int]Database{}, nil
	}
	sort.Ints(ports)
	return s.Directory.DatabasesByPort(ctx, ports, since)
}

type attributedSource struct {
	database Database
	sources  map[string]*Source
}

// attribute ties each series to exactly one database: by the port it hit when it
// was dropped at the public edge, otherwise by the cluster it named.
// A namespace may hold several databases, so the namespace alone is never
// enough: a series naming no cluster, an unknown one, or more than one
// database is counted as unattributed and shown under no database.
func (s *Service) attribute(found []series, known map[string][]Database, held map[int]Database) (map[string]*attributedSource, int) {
	byProject := map[string]*attributedSource{}
	unattributed := 0
	for _, entry := range found {
		database, ok := s.databaseFor(entry, known, held)
		if !ok {
			unattributed++
			continue
		}
		target := byProject[database.ProjectID]
		if target == nil {
			target = &attributedSource{database: database, sources: map[string]*Source{}}
			byProject[database.ProjectID] = target
		}
		source := target.sources[entry.address]
		if source == nil {
			source = &Source{Address: entry.address}
			target.sources[entry.address] = source
		}
		entry.bump(source, entry.count)
	}
	return byProject, unattributed
}

func (s *Service) databaseFor(entry series, known map[string][]Database, held map[int]Database) (Database, bool) {
	if entry.port != 0 {
		if !slices.Contains(s.EdgeAddresses, entry.edge) {
			return Database{}, false
		}
		database, ok := held[entry.port]
		return database, ok
	}
	return s.databaseOf(entry, known[entry.namespace])
}

func (s *Service) databaseOf(entry series, candidates []Database) (Database, bool) {
	var matched []Database
	for _, database := range candidates {
		if slices.Contains(entry.clusters, s.ClusterOf(database)) {
			matched = append(matched, database)
		}
	}
	if len(matched) != 1 {
		return Database{}, false
	}
	return matched[0], true
}

func assemble(byProject map[string]*attributedSource) ([]DatabaseView, []SharedSource) {
	views := make([]DatabaseView, 0, len(byProject))
	hits := map[string][]string{}
	for projectID, target := range byProject {
		database := target.database
		list := make([]Source, 0, len(target.sources))
		for address, source := range target.sources {
			list = append(list, *source)
			hits[address] = append(hits[address], projectID)
		}
		sort.Slice(list, func(i, j int) bool {
			if list[i].total() != list[j].total() {
				return list[i].total() > list[j].total()
			}
			return list[i].Address < list[j].Address
		})
		if len(list) > MaxSourcesPerDatabase {
			list = list[:MaxSourcesPerDatabase]
		}
		views = append(views, DatabaseView{ProjectID: database.ProjectID, Name: database.Name, Org: OrgRef{ID: database.OrgID, Name: database.OrgName}, DocumentDB: database.DocumentDB, Sources: list})
	}
	sort.Slice(views, func(i, j int) bool {
		if a, b := views[i].Sources[0].total(), views[j].Sources[0].total(); a != b {
			return a > b
		}
		return views[i].ProjectID < views[j].ProjectID
	})
	return views, sharedSources(hits)
}

func sharedSources(hits map[string][]string) []SharedSource {
	shared := []SharedSource{}
	for address, projects := range hits {
		if len(projects) >= SharedSourceMinDatabases {
			sort.Strings(projects)
			shared = append(shared, SharedSource{Address: address, Databases: len(projects), ProjectID: projects})
		}
	}
	sort.Slice(shared, func(i, j int) bool {
		if shared[i].Databases != shared[j].Databases {
			return shared[i].Databases > shared[j].Databases
		}
		return shared[i].Address < shared[j].Address
	})
	return shared
}
