package postgres

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

// played is one customer's bill, played through the functions that join and settle a slot, beside the truth: when each
// database was up. Every change is sampled before and after, as the plan budget does.
type played struct {
	databases []*playedDatabase
	rows      []playedRow
	app       int64
	story     []string
	last      int
}

type playedDatabase struct {
	name, status string
	cpu          int64
	slept        bool
	since        int
	up           []upSpan
	seenRunning  []int
}

type upSpan struct {
	from, to int
	cpu      int64
	pausing  bool
}

type playedRow struct {
	services []planbudget.ServiceUse
	cpu      int64
}

const slotSeconds = int(meterSlot / time.Second)

func second(s int) time.Time { return slotStart.Add(time.Duration(s) * time.Second) }

func (p *played) list() []planbudget.ServiceUse {
	var services []planbudget.ServiceUse
	slept := map[string]bool{}
	for _, d := range p.databases {
		size := planbudget.Size{CPUMilli: d.cpu, MemoryBytes: d.cpu << 20, DiskBytes: 5}
		if d.status == "PAUSED" || d.status == "PENDING_DELETION" {
			size.CPUMilli, size.MemoryBytes = 0, 0
		}
		services = append(services, planbudget.ServiceUse{Kind: planbudget.KindDatabase, ProjectID: d.name, Status: d.status, Size: size, Waiting: d.status == "PENDING_DELETION"})
		slept[d.name] = d.slept
	}
	services = append(services, planbudget.ServiceUse{Kind: planbudget.KindApp, ProjectID: "a", Size: planbudget.Size{CPUMilli: p.app}})
	return stopBill(deferCompute(services, slept))
}

func (p *played) sample(now int) {
	slot, services := now/slotSeconds, p.list()
	at := slotAt{start: second(slot * slotSeconds), now: second(now), last: second(max(p.last, slot*slotSeconds))}
	for len(p.rows) <= slot {
		p.rows = append(p.rows, playedRow{})
	}
	var billed int64
	for _, service := range services {
		if service.Kind == planbudget.KindDatabase {
			billed += service.Size.CPUMilli
		}
	}
	row := &p.rows[slot]
	row.services, row.cpu, p.last = joinSamples(row.services, services, at), max(row.cpu, billed), now
	for _, d := range p.databases {
		if d.status == "ACTIVE" {
			d.seenRunning = append(d.seenRunning, now)
		}
	}
	for k := max(0, slot-3); k < slot; k++ {
		if !slices.ContainsFunc(p.rows[k].services, func(s planbudget.ServiceUse) bool { return s.Full != nil || s.Ran != nil }) {
			continue // waitingSlots does not hand it over
		}
		services, owed := settleServices(p.rows[k].services, nil, false, runningNow(services), second(k*slotSeconds), second((k+1)*slotSeconds))
		p.rows[k] = playedRow{services, max(p.rows[k].cpu, owed.CPUMilli)}
	}
}

// change is one click or step on a database: status, or its size when cpu is set.
func (p *played) change(d *playedDatabase, now int, status string, cpu int64) {
	p.sample(now)
	p.closeSpan(d, now)
	d.status, d.cpu = status, cpu
	p.story = append(p.story, fmt.Sprintf("%s:%s/%d@%d.%d", d.name, status, cpu, now/slotSeconds, now%slotSeconds))
	p.sample(now)
}

func (p *played) closeSpan(d *playedDatabase, now int) {
	if d.status == "ACTIVE" || d.status == "PAUSING" {
		d.up = append(d.up, upSpan{d.since, now, d.cpu, d.status == "PAUSING"})
	}
	d.since = now
}

// check compares each of the first slots with what ran in it: never cheaper than what is owed, never dearer than its
// dearest moment, which is what a customer without this rule pays.
func (p *played) check(slots int) error {
	for slot := range slots {
		owed, moments := p.ran(slot)
		var dearest int64
		for _, at := range moments {
			dearest = max(dearest, p.upAt(at))
		}
		paid := p.rows[slot].cpu
		if paid*int64(slotSeconds) < owed || paid > dearest+int64(len(moments)) { // each size is rounded up
			return fmt.Errorf("slot %d pays %d CPU, ran %d, dearest moment %d: %s", slot, paid, owed/int64(slotSeconds), dearest, strings.Join(p.story, " "))
		}
	}
	return nil
}

// ran is what the databases owe for a slot, in CPU seconds, and the moments at which one of them came up in it.
func (p *played) ran(slot int) (owed int64, moments []int) {
	from, to := slot*slotSeconds, (slot+1)*slotSeconds
	for _, d := range p.databases {
		for _, span := range d.up {
			a, b := max(span.from, from), min(span.to, to)
			if a > b || span.from >= to {
				continue
			}
			moments = append(moments, a)
			if !span.pausing || d.runsAgain(b, to+3*slotSeconds) {
				owed += span.cpu * int64(b-a)
			}
		}
	}
	return owed, moments
}

// upAt is the size of all databases that are up at one moment, a pausing one included.
func (p *played) upAt(at int) (sum int64) {
	for _, d := range p.databases {
		var most int64
		for _, span := range d.up {
			if span.from <= at && at <= span.to {
				most = max(most, span.cpu)
			}
		}
		sum += most
	}
	return sum
}

func (d *playedDatabase) runsAgain(after, before int) bool {
	return slices.ContainsFunc(d.seenRunning, func(at int) bool { return at >= after && at < before })
}

var roundOfAPause = []string{"ACTIVE", "PAUSING", "PAUSED", "RESUMING"}

// orders are all ways to mix the steps of several databases, each doing its own steps in turn.
func orders(databases, steps int) (all [][]int) {
	left := slices.Repeat([]int{steps}, databases)
	var pick func(order []int)
	pick = func(order []int) {
		if len(order) == databases*steps {
			all = append(all, slices.Clone(order))
			return
		}
		for d := range databases {
			if left[d] > 0 {
				left[d]--
				pick(append(order, d))
				left[d]++
			}
		}
	}
	pick(nil)
	return all
}

// playOrder repeats one order of steps in six slots. start and kinds hold each database's first state and whether it
// has slept, as digits; early puts the steps at the start of the slot, else they fill it.
func playOrder(order []int, databases, start, kinds int, early bool) error {
	p := &played{}
	at := make([]int, databases)
	for i := range databases {
		at[i] = start >> (2 * i) & 3
		p.databases = append(p.databases, &playedDatabase{name: string(rune('a' + i)), status: roundOfAPause[at[i]], cpu: 500 << i, slept: kinds>>i&1 == 1})
	}
	gap := slotSeconds / (len(order) + 1)
	if early {
		gap = 7
	}
	for slot := range 6 {
		p.sample(slot * slotSeconds)
		for i, d := range order {
			at[d] = (at[d] + 1) % len(roundOfAPause)
			p.change(p.databases[d], slot*slotSeconds+(i+1)*gap, roundOfAPause[at[d]], p.databases[d].cpu)
		}
	}
	for _, d := range p.databases {
		p.closeSpan(d, 6*slotSeconds)
	}
	return p.check(3)
}

// failures collects what went wrong and shows the first three.
type failures struct{ runs, wrong int }

func (f *failures) add(t *testing.T, err error) {
	t.Helper()
	f.runs++
	if err == nil {
		return
	}
	if f.wrong++; f.wrong <= 3 {
		t.Error(err)
	}
}

// Two databases that both go through a whole pause in every slot and three that go through half of one, from every
// state, in every order, always on and slept: each slot costs what ran in it and never more than its dearest moment.
func TestEveryOrderOfPausesOfSeveralDatabasesIsPaid(t *testing.T) {
	for _, c := range []struct{ databases, steps int }{{1, 4}, {2, 2}, {2, 4}, {3, 2}} {
		for kinds := range 1 << c.databases {
			t.Run(fmt.Sprintf("%d databases, %d steps, slept %b", c.databases, c.steps, kinds), func(t *testing.T) {
				t.Parallel()
				playEveryOrder(t, c.databases, c.steps, kinds)
			})
		}
	}
}

func playEveryOrder(t *testing.T, databases, steps, kinds int) {
	var found failures
	for _, order := range orders(databases, steps) {
		for start := range 1 << (2 * databases) {
			found.add(t, playOrder(order, databases, start, kinds, false))
			if databases < 3 {
				found.add(t, playOrder(order, databases, start, kinds, true))
			}
		}
	}
	t.Logf("RESULT %d orders played, %d wrong", found.runs, found.wrong)
}

// playRandom clicks at random on databases of mixed kinds and sizes for half an hour: pause, give up, delete, take back,
// resume, a new size, and an app that comes and goes.
func playRandom(seed int64, databases int) error {
	r := rand.New(rand.NewSource(seed))
	sizes := []int64{500, 1000, 2000}
	p := &played{}
	for i := range databases {
		p.databases = append(p.databases, &playedDatabase{name: string(rune('a' + i)), status: []string{"ACTIVE", "PAUSED"}[r.Intn(2)], cpu: sizes[r.Intn(3)], slept: r.Intn(3) > 0})
	}
	const slots = 6
	busy := make([]int, databases)
	for now := range slots * slotSeconds {
		if now%slotSeconds == int(seed%60) {
			p.sample(now)
		}
		for i, d := range p.databases {
			if now >= busy[i] && r.Intn(25) == 0 {
				busy[i] = now + 1 + r.Intn([]int{2, 10, 40, 150, 400}[r.Intn(5)])
				p.clickAtRandom(r, d, now, sizes)
			}
		}
		if r.Intn(200) == 0 {
			p.sample(now)
			p.app = 3000 - p.app
			p.sample(now)
		}
	}
	for _, d := range p.databases {
		p.closeSpan(d, slots*slotSeconds)
	}
	for k := slots; k < slots+4; k++ {
		p.sample(k*slotSeconds + 30)
	}
	return p.check(slots)
}

func (p *played) clickAtRandom(r *rand.Rand, d *playedDatabase, now int, sizes []int64) {
	next := map[string][]string{
		"ACTIVE": {"PAUSING", "PAUSING", "PAUSING", "ACTIVE"}, "PAUSING": {"PAUSED", "PAUSED", "PENDING_DELETION", "ACTIVE"},
		"PAUSED": {"RESUMING", "RESUMING", "PENDING_DELETION"}, "PENDING_DELETION": {"RESUMING"}, "RESUMING": {"ACTIVE"},
	}[d.status]
	to, cpu := next[r.Intn(len(next))], d.cpu
	if d.status == "ACTIVE" && to == "ACTIVE" {
		cpu = sizes[r.Intn(len(sizes))]
	}
	p.change(d, now, to, cpu)
}

func TestRandomClicksOnSeveralDatabasesArePaid(t *testing.T) {
	for databases := 1; databases <= 3; databases++ {
		for part := range randomParts {
			t.Run(fmt.Sprintf("%d databases, part %d", databases, part), func(t *testing.T) {
				t.Parallel()
				var found failures
				for seed := part * randomRuns; seed < (part+1)*randomRuns; seed++ {
					found.add(t, playRandom(int64(seed), databases))
				}
				t.Logf("RESULT %d half hours played, %d wrong", found.runs, found.wrong)
			})
		}
	}
}

const randomParts, randomRuns = 4, 500
