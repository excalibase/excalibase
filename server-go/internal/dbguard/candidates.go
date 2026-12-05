package dbguard

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/excalibase/provisioning-poc/internal/attackview"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// candidates are the sources over a threshold, the worst first. Failed logins
// are read only for a database whose logs name them; a DocumentDB project is
// judged on its connections alone. With no flow in the last day the exporter
// is silent, and the connection rule is not trusted.
func (d *Detector) candidates(report *attackview.Report, result *TickResult) []candidate {
	var found []candidate
	for _, database := range report.Databases {
		for _, source := range database.Sources {
			if entry, ok := d.judge(database, source, report.Sources.HubbleFlows); ok {
				found = append(found, entry)
			}
		}
	}
	slices.SortFunc(found, func(a, b candidate) int {
		return cmp.Or(cmp.Compare(b.count, a.count), cmp.Compare(a.projectID, b.projectID), cmp.Compare(a.address, b.address))
	})
	return found
}

func (d *Detector) judge(database attackview.DatabaseView, source attackview.Source, flowsSeen bool) (candidate, bool) {
	if !database.DocumentDB && source.FailedLogins >= int64(d.settings.LoginThreshold) {
		return candidate{database.ProjectID, source.Address, domain.DBBanReasonFailedLogins, source.FailedLogins}, true
	}
	if flowsSeen && source.SynFlows >= int64(d.settings.ConnThreshold) {
		return candidate{database.ProjectID, source.Address, domain.DBBanReasonConnectionFlood, source.SynFlows}, true
	}
	return candidate{}, false
}

// noteFor is the ban's one-line note: counts only, never a log line.
func (d *Detector) noteFor(entry candidate) string {
	if entry.reason == domain.DBBanReasonFailedLogins {
		return fmt.Sprintf("%d failed logins in %s", entry.count, d.settings.Window)
	}
	return fmt.Sprintf("%d new connections in %s", entry.count, d.settings.Window)
}
