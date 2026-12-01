// Package attackview answers who is hitting which database, from Hubble flows
// and failed database logins in Loki (EXC-924). It reads; it never blocks.
package attackview

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sort"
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

func (w Window) duration() time.Duration {
	if w == Window24h {
		return 24 * time.Hour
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
	ProjectID string
	Name      string
	OrgID     string
	OrgName   string
}

// Directory maps project namespaces to databases; a namespace it does not
// know is left out of the answer.
type Directory interface {
	DatabasesByNamespace(ctx context.Context, namespaces []string) (map[string]Database, error)
}

type Service struct {
	Reader     Reader
	Directory  Directory
	SingleHost bool
	Now        func() time.Time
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
	ProjectID string   `json:"projectId"`
	Name      string   `json:"name"`
	Org       OrgRef   `json:"org"`
	Sources   []Source `json:"sources"`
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
	Mode               Mode           `json:"mode"`
	Reason             string         `json:"reason,omitempty"`
	Window             string         `json:"window"`
	GeneratedAt        time.Time      `json:"generatedAt"`
	Sources            SourceStatus   `json:"sources"`
	Databases          []DatabaseView `json:"databases"`
	SharedSources      []SharedSource `json:"sharedSources"`
	UnmappedNamespaces int            `json:"unmappedNamespaces"`
}

type counts = map[string]map[string]*Source

func (s *Service) Report(ctx context.Context, window Window) (*Report, error) {
	now := s.Now()
	report := &Report{Mode: ModeCluster, Window: string(window), GeneratedAt: now.UTC(), Databases: []DatabaseView{}, SharedSources: []SharedSource{}}
	if s.SingleHost {
		report.Mode, report.Reason = ModeHostOnly, hostOnlyReason
		return report, nil
	}
	if s.Reader == nil {
		return nil, ErrNoDataSource
	}
	byNamespace, err := s.collect(ctx, window, now)
	if err != nil {
		return nil, err
	}
	known, err := s.known(ctx, byNamespace)
	if err != nil {
		return nil, err
	}
	report.UnmappedNamespaces = len(byNamespace) - len(known)
	report.Databases, report.SharedSources = assemble(byNamespace, known)
	flows, err := s.Reader.CountLines(ctx, hubbleSelector, now.Add(-24*time.Hour).UnixNano(), now.UnixNano())
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSourceFailed, err)
	}
	report.Sources.HubbleFlows = flows > 0
	return report, nil
}

func (s *Service) collect(ctx context.Context, window Window, now time.Time) (counts, error) {
	byNamespace := counts{}
	for _, signal := range signals(window) {
		samples, err := s.Reader.InstantVector(ctx, signal.query, now.UnixNano())
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrSourceFailed, err)
		}
		for _, sample := range samples {
			signal.add(byNamespace, sample)
		}
	}
	return byNamespace, nil
}

func (s *Service) known(ctx context.Context, byNamespace counts) (map[string]Database, error) {
	namespaces := make([]string, 0, len(byNamespace))
	for namespace := range byNamespace {
		namespaces = append(namespaces, namespace)
	}
	sort.Strings(namespaces)
	if len(namespaces) == 0 {
		return map[string]Database{}, nil
	}
	return s.Directory.DatabasesByNamespace(ctx, namespaces)
}

func addSample(byNamespace counts, sample Sample, bump func(*Source, int64)) {
	namespace, address := sample.Labels["namespace"], sample.Labels["src"]
	parsed, err := netip.ParseAddr(address)
	if namespace == "" || err != nil {
		return
	}
	address = parsed.String()
	if byNamespace[namespace] == nil {
		byNamespace[namespace] = map[string]*Source{}
	}
	entry := byNamespace[namespace][address]
	if entry == nil {
		entry = &Source{Address: address}
		byNamespace[namespace][address] = entry
	}
	bump(entry, int64(sample.Value))
}

func assemble(byNamespace counts, known map[string]Database) ([]DatabaseView, []SharedSource) {
	views := make([]DatabaseView, 0, len(known))
	hits := map[string][]string{}
	for namespace, sources := range byNamespace {
		database, ok := known[namespace]
		if !ok {
			continue
		}
		list := make([]Source, 0, len(sources))
		for address, source := range sources {
			list = append(list, *source)
			hits[address] = append(hits[address], database.ProjectID)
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
		views = append(views, DatabaseView{ProjectID: database.ProjectID, Name: database.Name, Org: OrgRef{ID: database.OrgID, Name: database.OrgName}, Sources: list})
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
