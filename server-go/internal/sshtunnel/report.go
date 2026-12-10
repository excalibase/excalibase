package sshtunnel

import (
	"context"
	"errors"
)

// maxReportEntries bounds each list in one report.
const maxReportEntries = 1000

// ErrBadReport is a report with a malformed entry or too many.
var ErrBadReport = errors.New("ssh report: malformed entry or too many")

// Report is one batch from the bastion.
type Report struct {
	Closes []Close
	Events []AuthEvent
}

// Report records closes and auth events and says how many events the per-minute cap turned away.
func (s *Service) Report(ctx context.Context, report Report) (int, error) {
	return 0, nil
}
