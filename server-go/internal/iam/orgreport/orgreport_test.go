package orgreport

import (
	"context"
	"testing"
)

func TestResolvedWithoutAReportIsNothing(t *testing.T) {
	ctx := context.Background()
	Resolved(ctx, "org-a")
	if Collecting(ctx) {
		t.Error("a bare context is collecting")
	}
}

func TestAHandlerReportsTheOrgItResolved(t *testing.T) {
	ctx, report := With(context.Background())
	if !Collecting(ctx) || report.Org() != "" {
		t.Fatalf("collecting=%v org=%q before any report", Collecting(ctx), report.Org())
	}
	Resolved(ctx, "org-a")
	if got := report.Org(); got != "org-a" {
		t.Errorf("org %q", got)
	}
}

func TestTheLastOrgReportedStands(t *testing.T) {
	ctx, report := With(context.Background())
	Resolved(ctx, "org-a")
	Resolved(ctx, "org-b")
	if got := report.Org(); got != "org-b" {
		t.Errorf("org %q", got)
	}
}

func TestAReportInAnotherGoroutineIsSafe(t *testing.T) {
	ctx, report := With(context.Background())
	done := make(chan struct{})
	go func() {
		Resolved(ctx, "org-a")
		close(done)
	}()
	<-done
	if report.Org() != "org-a" {
		t.Errorf("org %q", report.Org())
	}
}
