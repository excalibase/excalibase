// Package orgreport lets a handler tell the shadow check which org it resolved from a request body
// (EXC-978). The check reads the answer after the response, so nothing is buffered and the handler's own
// answer is untouched; without the check there is no report on the context and Resolved does nothing.
package orgreport

import (
	"context"
	"sync/atomic"
)

type reportKey struct{}

// Report is the org a handler resolved, kept for the shadow check.
type Report struct {
	org atomic.Pointer[string]
}

// With puts a new report on the context.
func With(ctx context.Context) (context.Context, *Report) {
	report := &Report{}
	return context.WithValue(ctx, reportKey{}, report), report
}

// Collecting is whether anyone will read what Resolved is told.
func Collecting(ctx context.Context) bool {
	_, collecting := ctx.Value(reportKey{}).(*Report)
	return collecting
}

// Resolved is a handler saying that the org it checks the caller against is orgID. The id is what the
// request named; the shadow check looks it up again and trusts nothing about it.
func Resolved(ctx context.Context, orgID string) {
	if report, collecting := ctx.Value(reportKey{}).(*Report); collecting {
		report.org.Store(&orgID)
	}
}

// Org is the last org reported, or "" when none was.
func (r *Report) Org() string {
	if org := r.org.Load(); org != nil {
		return *org
	}
	return ""
}
