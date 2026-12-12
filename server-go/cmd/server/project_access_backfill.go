package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// projectAccessBackfiller is the client's side of the boot backfill.
type projectAccessBackfiller interface {
	ArmProjectAccessGate()
	BackfillProjectAccess(ctx context.Context) (k8s.BackfillReport, error)
	RetryListProjectNamespaces(ctx context.Context, backoff k8s.Backoff) ([]string, error)
	RetryProjectAccess(ctx context.Context, namespaces []string, backoff k8s.Backoff) []error
}

// startProjectAccessBackfill binds provisioning in project namespaces that
// predate the tenant role, in the background. Boot must not wait for it: with
// 149 namespaces it outlasted the liveness probe. Until a namespace is bound,
// requests into it wait (see k8s accessGate). A failure is logged, not fatal:
// the platform still runs and the namespaces it could bind work.
func startProjectAccessBackfill(client projectAccessBackfiller, role string, logf func(string, ...any)) {
	if role == "" {
		return
	}
	client.ArmProjectAccessGate()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), projectAccessBackfillBudget)
		defer cancel()
		report, err := client.BackfillProjectAccess(ctx)
		logf("project namespace access backfill: %d bound, %d failed in %s", report.Bound, report.Failed, report.Duration.Round(time.Millisecond))
		if err != nil {
			logf("WARN: project namespace access backfill: %v", err)
		}
		retryProjectAccess(client, report, logf)
	}()
}

// retryProjectAccess keeps binding what the backfill could not, for as long as
// the process runs: an unbound namespace makes the storage budget refuse every
// reservation until it is bound. A boot whose list failed binds nothing, so the
// list is retried first. A configuration error is not retried: waiting does not fix it.
func retryProjectAccess(client projectAccessBackfiller, report k8s.BackfillReport, logf func(string, ...any)) {
	backoff := k8s.DefaultRetryBackoff
	backoff.OnRound = logRetryRound(logf)
	namespaces := report.FailedNamespaces
	if report.ListFailed {
		logf("project namespace access: retrying the namespace list")
		listed, err := client.RetryListProjectNamespaces(context.Background(), backoff)
		if err != nil {
			logf("WARN: project namespace access: the namespace list never worked: %v", err)
			return
		}
		namespaces = listed
	}
	if len(namespaces) == 0 {
		return
	}
	logf("project namespace access: retrying %d namespace(s) that could not be bound", len(namespaces))
	remaining := client.RetryProjectAccess(context.Background(), namespaces, backoff)
	logf("project namespace access: retry finished, %d namespace(s) still unbound: %v", len(remaining), remaining)
}

// retryLogEvery is how often a round that left namespaces unbound is logged after the first.
const retryLogEvery = 10

// logRetryRound logs what still fails on the first round and every retryLogEvery-th after it,
// so a fault that never clears is visible without a line per round.
func logRetryRound(logf func(string, ...any)) func(round int, failed map[string]error) {
	return func(round int, failed map[string]error) {
		if round%retryLogEvery != 1 {
			return
		}
		var reasons []string
		for _, name := range slices.Sorted(maps.Keys(failed)) {
			reasons = append(reasons, fmt.Sprintf("%s: %v", name, failed[name]))
		}
		logf("WARN: project namespace access: round %d, %d namespace(s) still unbound: %s", round, len(failed), strings.Join(reasons, "; "))
	}
}

// projectAccessBackfillBudget bounds the background binding of existing project namespaces.
const projectAccessBackfillBudget = 5 * time.Minute
