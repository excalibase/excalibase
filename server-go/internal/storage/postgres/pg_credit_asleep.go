package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

// meterSlot is the credit meter's sample slot; stretchRound is what an awake
// stretch of a serverless database is rounded up to.
const (
	stateAsleep  = "asleep"
	meterSlot    = 5 * time.Minute
	stretchRound = time.Minute
)

// stateEvent is one recorded change of a serverless database's sleep state.
// Only 'asleep' stops the compute meter: sleeping, awake and a dropped route
// (recorded as awake) all count.
type stateEvent struct {
	state string
	at    time.Time
}

type stretch struct {
	start, end time.Time
	known      bool // the start was recorded, so the stretch rounds up
	open       bool
}

// awakeShare is how long the database is billed as awake inside [from, to):
// each awake stretch is rounded up to a whole minute, an open one runs to the
// end of the window, and the slot cuts it without counting any part twice.
// events are ordered by time; none at all means awake throughout.
func awakeShare(events []stateEvent, from, to time.Time) time.Duration {
	stretches := awakeStretches(events)
	var total time.Duration
	for i, s := range stretches {
		end := s.end
		switch {
		case s.open:
			end = to
		case s.known:
			end = s.start.Add(roundUp(s.end.Sub(s.start), stretchRound))
		}
		if i+1 < len(stretches) && end.After(stretches[i+1].start) {
			end = stretches[i+1].start
		}
		total += overlap(s.start, end, from, to)
	}
	return total
}

func awakeStretches(events []stateEvent) []stretch {
	if len(events) == 0 {
		return []stretch{{open: true}}
	}
	var stretches []stretch
	current := stretch{open: true} // awake before the first record, from an unknown moment
	if events[0].state != stateAsleep {
		current.start, current.known = events[0].at, true
	}
	awake := true
	for _, e := range events {
		switch {
		case e.state == stateAsleep && awake:
			current.end, current.open, awake = e.at, false, false
			stretches = append(stretches, current)
		case e.state != stateAsleep && !awake:
			current, awake = stretch{start: e.at, known: true, open: true}, true
		}
	}
	if awake {
		stretches = append(stretches, current)
	}
	return stretches
}

func roundUp(d, unit time.Duration) time.Duration {
	return (d + unit - 1) / unit * unit
}

func overlap(start, end, from, to time.Time) time.Duration {
	if start.Before(from) {
		start = from
	}
	if end.After(to) {
		end = to
	}
	if !end.After(start) {
		return 0
	}
	return end.Sub(start)
}

// scaleCompute bills CPU and memory for the awake share of the slot, rounded up
// so the share is never under-billed; the disk is billed in full.
func scaleCompute(size planbudget.Size, awake time.Duration) planbudget.Size {
	if awake >= meterSlot {
		return size
	}
	size.CPUMilli = scaleUp(size.CPUMilli, awake)
	size.MemoryBytes = scaleUp(size.MemoryBytes, awake)
	return size
}

func scaleUp(value int64, awake time.Duration) int64 {
	slot := int64(meterSlot / time.Second)
	return (value*int64(awake/time.Second) + slot - 1) / slot
}

// stateEvents reads the state changes that touch [from-1min, to): those whose
// state still held at the start of that window, and those after it. The extra
// minute lets a stretch that ended just before the slot round up into it.
func stateEvents(ctx context.Context, q planbudget.Querier, orgID string, from, to time.Time) (map[string][]stateEvent, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT project_id, state, at FROM (
			SELECT l.project_id, l.state, l.at, l.id,
			       lead(l.at) OVER (PARTITION BY l.project_id ORDER BY l.at, l.id) AS next_at
			FROM serverless_state_log l JOIN database_instances d ON d.project_id = l.project_id
			WHERE d.org_id = $1) e
		WHERE e.at < $3 AND COALESCE(e.next_at, 'infinity') > $2
		ORDER BY project_id, at, id`, orgID, from.Add(-stretchRound), to)
	if err != nil {
		return nil, fmt.Errorf("read the serverless state changes: %w", err)
	}
	defer rows.Close()
	events := map[string][]stateEvent{}
	for rows.Next() {
		var projectID string
		var e stateEvent
		if err := rows.Scan(&projectID, &e.state, &e.at); err != nil {
			return nil, fmt.Errorf("scan a serverless state change: %w", err)
		}
		events[projectID] = append(events[projectID], e)
	}
	return events, rows.Err()
}

func currentSlot(ctx context.Context, q planbudget.Querier) (time.Time, error) {
	var from time.Time
	err := q.QueryRowContext(ctx, `SELECT date_bin('5 minutes', now(), TIMESTAMPTZ '2000-01-01')`).Scan(&from)
	return from, err
}

// trackedProjects are the org's databases with a recorded sleep state: serverless
// ones that have slept at least once. Any other database is always awake.
func trackedProjects(ctx context.Context, q planbudget.Querier, orgID string) (map[string]bool, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT DISTINCT l.project_id FROM serverless_state_log l
		JOIN database_instances d ON d.project_id = l.project_id WHERE d.org_id = $1`, orgID)
	if err != nil {
		return nil, fmt.Errorf("read the serverless databases that have slept: %w", err)
	}
	defer rows.Close()
	tracked := map[string]bool{}
	for rows.Next() {
		var projectID string
		if err := rows.Scan(&projectID); err != nil {
			return nil, fmt.Errorf("scan a serverless database: %w", err)
		}
		tracked[projectID] = true
	}
	return tracked, rows.Err()
}

// deferCompute leaves the compute of a tracked database out of the open slot and
// remembers its full size: the slot is not over, so what it was awake for is not
// known. settleServices bills it once the slot has closed.
func deferCompute(services []planbudget.ServiceUse, tracked map[string]bool) []planbudget.ServiceUse {
	for i, service := range services {
		if service.Kind == planbudget.KindDatabase && tracked[service.ProjectID] {
			full := service.Size
			services[i].Full = &full
			services[i].Size = planbudget.Size{DiskBytes: full.DiskBytes, Services: full.Services}
		}
	}
	return services
}

// applyAsleep defers the compute of every serverless database that has slept to
// the slot's close. A state that cannot be read leaves every database billed in
// full: an error never under-bills. The read runs under a savepoint, so a failed
// read cannot abort the sample's transaction.
func applyAsleep(ctx context.Context, q planbudget.Querier, orgID string, services []planbudget.ServiceUse) []planbudget.ServiceUse {
	tracked, err := underSavepoint(ctx, q, orgID, func() (map[string]bool, error) { return trackedProjects(ctx, q, orgID) })
	if err != nil {
		log.Printf("WARN: credit meter: %v; every database of %s is counted in full", err, orgID)
		return services
	}
	return deferCompute(services, tracked)
}

// underSavepoint runs read so that its failure leaves the transaction usable.
func underSavepoint[T any](ctx context.Context, q planbudget.Querier, orgID string, read func() (T, error)) (T, error) {
	var zero T
	if _, err := q.ExecContext(ctx, `SAVEPOINT serverless_state`); err != nil {
		return zero, err
	}
	value, err := read()
	if err != nil {
		if _, rollbackErr := q.ExecContext(ctx, `ROLLBACK TO SAVEPOINT serverless_state`); rollbackErr != nil {
			log.Printf("WARN: credit meter: roll back the state read for %s: %v", orgID, rollbackErr)
		}
		return zero, err
	}
	if _, err := q.ExecContext(ctx, `RELEASE SAVEPOINT serverless_state`); err != nil {
		log.Printf("WARN: credit meter: release the state read for %s: %v", orgID, err)
	}
	return value, nil
}

// settleServices bills the compute a closed slot left out: each database that
// has a Full size gets it scaled to the minutes it was awake in [from, to). A state
// that could not be read (unreadable) bills the whole slot. It returns the compute added.
func settleServices(services []planbudget.ServiceUse, events map[string][]stateEvent, unreadable bool, from, to time.Time) ([]planbudget.ServiceUse, planbudget.Size) {
	var added planbudget.Size
	for i, service := range services {
		if service.Full == nil {
			continue
		}
		billed := *service.Full
		if !unreadable {
			billed = scaleCompute(*service.Full, awakeShare(events[service.ProjectID], from, to))
		}
		added.CPUMilli += billed.CPUMilli - service.Size.CPUMilli
		added.MemoryBytes += billed.MemoryBytes - service.Size.MemoryBytes
		services[i].Size, services[i].Full = billed, nil
	}
	return services, added
}

type closedSlot struct {
	start    time.Time
	services []planbudget.ServiceUse
}

// settleClosedSlots bills the compute of the org's last three closed slots that
// still wait for it, so a pass that failed is made up by the next. It never fails
// the sample: what it cannot settle waits for the next pass.
func settleClosedSlots(ctx context.Context, q planbudget.Querier, orgID string) {
	if _, err := underSavepoint(ctx, q, orgID, func() (struct{}, error) { return struct{}{}, settleSlots(ctx, q, orgID) }); err != nil {
		log.Printf("WARN: credit meter: settle the closed slots of %s: %v; they are settled by a later sample", orgID, err)
	}
}

func settleSlots(ctx context.Context, q planbudget.Querier, orgID string) error {
	open, err := currentSlot(ctx, q)
	if err != nil {
		return err
	}
	slots, err := waitingSlots(ctx, q, orgID, open.Add(-3*meterSlot), open)
	if err != nil {
		return err
	}
	for _, slot := range slots {
		events, readErr := stateEvents(ctx, q, orgID, slot.start, slot.start.Add(meterSlot))
		if readErr != nil {
			log.Printf("WARN: credit meter: %v; %s's closed slot is billed in full", readErr, orgID)
		}
		// Only serverless databases settle here, so the awake compute is also the database share billing reads (EXC-998).
		services, added := settleServices(slot.services, events, readErr != nil, slot.start, slot.start.Add(meterSlot))
		breakdown, err := json.Marshal(services)
		if err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `
			UPDATE usage_samples SET cpu_milli = cpu_milli + $3, memory_bytes = memory_bytes + $4, breakdown = $5,
				database_cpu_milli = database_cpu_milli + $3, database_memory_bytes = database_memory_bytes + $4
			WHERE org_id = $1 AND slot_start = $2`, orgID, slot.start, added.CPUMilli, added.MemoryBytes, breakdown); err != nil {
			return fmt.Errorf("write the settled slot: %w", err)
		}
	}
	return nil
}

// waitingSlots are the slots in [from, to) with a database whose compute waits for the slot to close.
func waitingSlots(ctx context.Context, q planbudget.Querier, orgID string, from, to time.Time) ([]closedSlot, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT slot_start, breakdown FROM usage_samples
		WHERE org_id = $1 AND slot_start >= $2 AND slot_start < $3 AND breakdown::text LIKE '%"full"%'
		ORDER BY slot_start FOR UPDATE`, orgID, from, to)
	if err != nil {
		return nil, fmt.Errorf("read the closed slots: %w", err)
	}
	defer rows.Close()
	var slots []closedSlot
	for rows.Next() {
		var slot closedSlot
		var breakdown []byte
		if err := rows.Scan(&slot.start, &breakdown); err != nil {
			return nil, fmt.Errorf("scan a closed slot: %w", err)
		}
		if err := json.Unmarshal(breakdown, &slot.services); err != nil {
			return nil, fmt.Errorf("read a slot's breakdown: %w", err)
		}
		slots = append(slots, slot)
	}
	return slots, rows.Err()
}
