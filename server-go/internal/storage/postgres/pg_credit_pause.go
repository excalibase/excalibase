package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

// slotAt is the open slot's start, the moment of this sample and that of the one before it in the slot, which is the
// slot's start when there is none. All are on the database clock.
type slotAt struct{ start, now, last time.Time }

func openSlotNow(ctx context.Context, q planbudget.Querier) (slotAt, error) {
	var at slotAt
	if err := q.QueryRowContext(ctx, `SELECT date_bin('5 minutes', now(), TIMESTAMPTZ '2000-01-01'), now()`).Scan(&at.start, &at.now); err != nil {
		return slotAt{}, fmt.Errorf("read the open slot's time: %w", err)
	}
	at.last = at.start
	return at, nil
}

// readOpenSlot is what the samples of the open slot found so far. The caller holds the org lock.
func readOpenSlot(ctx context.Context, q planbudget.Querier, orgID string, at slotAt) ([]planbudget.ServiceUse, slotAt, error) {
	var breakdown []byte
	var last time.Time
	err := q.QueryRowContext(ctx, `SELECT breakdown, sampled_at FROM usage_samples WHERE org_id = $1 AND slot_start = $2`, orgID, at.start).Scan(&breakdown, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, at, nil
	}
	if err != nil {
		return nil, at, fmt.Errorf("read the open slot: %w", err)
	}
	var before []planbudget.ServiceUse
	if err := json.Unmarshal(breakdown, &before); err != nil {
		log.Printf("WARN: credit meter: the open slot of %s cannot be read and is written anew: %v", orgID, err)
		return nil, at, nil
	}
	// now is when the transaction began: a step that waited for the org lock can be behind the sample before it.
	if at.now.Before(last) {
		at.now = last
	}
	return before, slotAt{start: at.start, now: at.now, last: last}, nil
}

// joinSamples is the breakdown of a slot after one more sample: the list with the larger CPU, as the row keeps it, and
// with each database the runs of the slot so far, whichever list won.
func joinSamples(before, after []planbudget.ServiceUse, at slotAt) []planbudget.ServiceUse {
	joined := slices.Clone(after)
	if cpuOf(after) < cpuOf(before) {
		joined = slices.Clone(before)
	}
	for _, project := range databasesOf(before, after) {
		was, is := databaseOf(before, project), databaseOf(after, project)
		runs := nextRuns(runsOf(was, at.start), is, at)
		i := slices.IndexFunc(joined, func(s planbudget.ServiceUse) bool { return isDatabase(s, project) })
		if i < 0 {
			i, joined = len(joined), append(joined, planbudget.ServiceUse{Kind: planbudget.KindDatabase, ProjectID: project, Name: was.Name + is.Name})
		}
		if is.Full != nil {
			joined[i].Full = is.Full
		}
		if pausing(is) {
			joined[i].Full = nil // a server that knows no runs would bill all of it
		}
		if joined[i].Ran = runs; allSlot(runs, computeOf(joined[i]), at.start) {
			joined[i].Ran = nil
		}
	}
	return joined
}

// nextRuns is a database's runs after one more sample. A run ends with the first sample that sees something else and
// begins with the last one that did, so a sample that was missed never makes the slot cheaper. A database that runs
// again pays its pauses of this slot as well.
func nextRuns(before []planbudget.Run, is planbudget.ServiceUse, at slotAt) []planbudget.Run {
	runs, size, from := slices.Clone(before), computeOf(is), at.last
	if n := len(runs); n > 0 && runs[n-1].To == nil {
		if last := runs[n-1]; last.CPUMilli == size.CPUMilli && last.MemoryBytes == size.MemoryBytes && last.Pausing == pausing(is) {
			return runs
		}
		runs[n-1].To, from = &at.now, at.now
	}
	if size.CPUMilli == 0 {
		return runs
	}
	if !pausing(is) {
		runs = withPauses(runs)
	}
	return append(runs, planbudget.Run{From: from, CPUMilli: size.CPUMilli, MemoryBytes: size.MemoryBytes, Pausing: pausing(is)})
}

// withPauses are the runs of a database that runs again: its pauses are paid too.
func withPauses(runs []planbudget.Run) []planbudget.Run {
	paid := slices.Clone(runs)
	for i := range paid {
		paid[i].Pausing = false
	}
	return paid
}

// runsOf is when a database of a slot ran. Without a word about it, it ran all slot at the size of its row.
func runsOf(service planbudget.ServiceUse, slot time.Time) []planbudget.Run {
	size := computeOf(service)
	if len(service.Ran) > 0 || size.CPUMilli == 0 {
		return service.Ran
	}
	return []planbudget.Run{{From: slot, CPUMilli: size.CPUMilli, MemoryBytes: size.MemoryBytes}}
}

// allSlot reports runs that say no more than the row without them.
func allSlot(runs []planbudget.Run, size planbudget.Size, slot time.Time) bool {
	return len(runs) == 1 && runs[0].From.Equal(slot) && runs[0].To == nil && !runs[0].Pausing &&
		runs[0].CPUMilli == size.CPUMilli && runs[0].MemoryBytes == size.MemoryBytes
}

// computeOf is the size a database runs at now, whether the open slot bills it already or leaves it out (Full).
func computeOf(service planbudget.ServiceUse) planbudget.Size {
	if service.Full != nil {
		return *service.Full
	}
	return service.Size
}

func pausing(service planbudget.ServiceUse) bool {
	return service.Status == string(domain.StatusPausing)
}

func isDatabase(service planbudget.ServiceUse, project string) bool {
	return service.Kind == planbudget.KindDatabase && service.ProjectID == project
}

func databaseOf(services []planbudget.ServiceUse, project string) planbudget.ServiceUse {
	for _, service := range services {
		if isDatabase(service, project) {
			return service
		}
	}
	return planbudget.ServiceUse{}
}

// databasesOf names every database of the lists once.
func databasesOf(lists ...[]planbudget.ServiceUse) (projects []string) {
	for _, service := range slices.Concat(lists...) {
		if service.Kind == planbudget.KindDatabase && !slices.Contains(projects, service.ProjectID) {
			projects = append(projects, service.ProjectID)
		}
	}
	return projects
}

func cpuOf(services []planbudget.ServiceUse) (cpu int64) {
	for _, service := range services {
		cpu += service.Size.CPUMilli
	}
	return cpu
}

// runningNow are the databases that run and do not pause: what a pause of theirs left open is paid.
func runningNow(services []planbudget.ServiceUse) map[string]bool {
	running := map[string]bool{}
	for _, service := range services {
		if service.Kind == planbudget.KindDatabase && computeOf(service).CPUMilli > 0 && !pausing(service) {
			running[service.ProjectID] = true
		}
	}
	return running
}
