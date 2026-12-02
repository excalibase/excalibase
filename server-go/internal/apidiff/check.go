package apidiff

import (
	"slices"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/graphqlnames"
)

// The kinds of break Check reports.
const (
	KindTableDropped    = "table_dropped"
	KindTableRenamed    = "table_renamed"
	KindColumnDropped   = "column_dropped"
	KindColumnRenamed   = "column_renamed"
	KindTypeChanged     = "type_changed"
	KindNotNullAdded    = "not_null_added"
	KindDefaultDropped  = "default_dropped"
	KindRelationRemoved = "relation_removed"
)

// Finding is one thing the change breaks for clients, with the exact
// GraphQL fields and REST endpoints it touches. Names are the ones clients
// use today, so they are what stops working.
type Finding struct {
	Kind string `json:"kind"`
	// Statement is the statement, from 1, after which the break first shows.
	Statement int      `json:"statement"`
	Table     string   `json:"table"`
	Column    string   `json:"column,omitempty"`
	Field     string   `json:"field,omitempty"`
	RenamedTo string   `json:"renamedTo,omitempty"`
	From      string   `json:"from,omitempty"`
	To        string   `json:"to,omitempty"`
	Summary   string   `json:"summary"`
	GraphQL   []string `json:"graphql"`
	REST      []string `json:"rest"`
}

// Check applies the analysed ops to before, in order, and lists what the
// result breaks for the API the engine generates. Each finding names the
// statement after which it first shows and stays. It reads nothing but its
// arguments.
func Check(before Snapshot, analysis Analysis) []Finding {
	run := checker{before: before, after: newState(before), beforeRels: relationships(before)}
	var findings []Finding
	firstSeen := map[string]int{}
	for start := 0; start < len(analysis.Ops); {
		statement := analysis.Statements[start]
		end := start
		for ; end < len(analysis.Ops) && analysis.Statements[end] == statement; end++ {
			analysis.Ops[end].apply(run.after)
		}
		findings = run.findings()
		firstSeen = seenSince(firstSeen, findings, statement)
		start = end
	}
	for at := range findings {
		findings[at].Statement = firstSeen[identity(findings[at])]
	}
	slices.SortFunc(findings, func(a, b Finding) int { return strings.Compare(sortKey(a), sortKey(b)) })
	return findings
}

// seenSince keeps when each finding still present first showed; one that
// went away and came back counts from its return.
func seenSince(before map[string]int, findings []Finding, statement int) map[string]int {
	seen := make(map[string]int, len(findings))
	for _, finding := range findings {
		key := identity(finding)
		if first, ok := before[key]; ok {
			seen[key] = first
		} else {
			seen[key] = statement
		}
	}
	return seen
}

func identity(f Finding) string {
	return strings.Join([]string{f.Kind, f.Table, f.Column, f.Field, f.RenamedTo, f.From, f.To}, "|")
}

func sortKey(f Finding) string { return f.Kind + ":" + f.Table + "." + f.Column + "." + f.Field }

func relationships(snap Snapshot) map[string][]graphqlnames.Relationship {
	return graphqlnames.Relationships(snap.Schema, snap.columnNames(), snap.Keys)
}

// currentNames maps each table's name before to its name now.
func currentNames(after *state) map[string]string {
	current := make(map[string]string, len(after.snap.Tables))
	for name := range after.snap.Tables {
		current[after.originOfTable(name)] = name
	}
	return current
}

type checker struct {
	before                Snapshot
	after                 *state
	current               map[string]string
	beforeRels, afterRels map[string][]graphqlnames.Relationship
}

// findings compares the state now with before.
func (c *checker) findings() []Finding {
	c.current, c.afterRels = currentNames(c.after), relationships(c.after.snap)
	var findings []Finding
	for _, name := range sortedNames(c.before.Tables) {
		findings = append(findings, c.table(c.before.Tables[name])...)
	}
	return findings
}

func (c *checker) table(was Table) []Finding {
	now, kept := c.current[was.Name]
	if !kept {
		return []Finding{tableGone(c.before, was, "")}
	}
	var findings []Finding
	if now != was.Name {
		findings = append(findings, tableGone(c.before, was, now))
	}
	findings = append(findings, c.columns(was, now)...)
	return append(findings, c.relations(was, now)...)
}

func (c *checker) columns(was Table, now string) []Finding {
	current := c.after.snap.Tables[now]
	byOrigin := make(map[string]Column, len(current.Columns))
	var findings []Finding
	for _, column := range current.Columns {
		origin := c.after.originOfColumn(now, column.Name)
		if origin != addedColumn {
			byOrigin[origin] = column
		} else if requiredOnInsert(column) && !was.View {
			findings = append(findings, notNullAdded(c.before, was, column.Name, "a new required column"))
		}
	}
	for _, column := range was.Columns {
		cur, kept := byOrigin[column.Name]
		if !kept {
			findings = append(findings, columnGone(c.before, was, column.Name, ""))
			continue
		}
		findings = append(findings, c.columnChanges(was, column, cur)...)
	}
	return findings
}

func requiredOnInsert(column Column) bool { return !column.Nullable && !column.HasDefault }

func (c *checker) columnChanges(was Table, before, now Column) []Finding {
	var findings []Finding
	if now.Name != before.Name {
		findings = append(findings, columnGone(c.before, was, before.Name, now.Name))
	}
	from := c.before.graphqlType(before)
	if to := c.after.snap.graphqlType(now); to != from {
		findings = append(findings, typeChanged(c.before, was, before.Name, from, to))
	}
	switch {
	case was.View || !requiredOnInsert(now) || requiredOnInsert(before):
	case before.Nullable:
		findings = append(findings, notNullAdded(c.before, was, before.Name, "now NOT NULL"))
	default:
		findings = append(findings, defaultDropped(c.before, was, before.Name))
	}
	return findings
}

// relations reports each relationship field the table had and no longer has.
func (c *checker) relations(was Table, now string) []Finding {
	kept := map[string]bool{}
	for _, field := range c.afterRels[now] {
		kept[field.Field], kept[field.DeprecatedName] = true, true
	}
	var findings []Finding
	for _, field := range c.beforeRels[was.Name] {
		for _, name := range []string{field.Field, field.DeprecatedName} {
			if name != "" && !kept[name] {
				findings = append(findings, relationRemoved(c.before, was, field, name))
			}
		}
	}
	return findings
}
