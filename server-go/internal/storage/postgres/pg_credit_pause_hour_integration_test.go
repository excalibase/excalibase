//go:build integration

package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credits"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

// hourRig plays an hour of twelve slots through the real status write, so the plan budget samples before and after
// each step as a click does. An event is written with its second of the slot, and the moments it leaves in the rows are
// put there afterwards.
type hourRig struct {
	t                 *testing.T
	store             *Store
	org, project, app string
	// beside is another customer whose database runs all hour: whatever the first one does, its bill stays the same.
	beside string
	// played is how many slots were played: only those are counted, whatever else the clock has closed meanwhile.
	played int
}

func newHourRig(t *testing.T, name string, slept bool) *hourRig {
	t.Helper()
	store := testStore(t)
	r := &hourRig{t: t, store: store, org: creditPerson(t, store, name), project: "proj-" + name, app: "app-" + name}
	fundOrg(t, store, r.org, "seed-"+name, credits.FromDollars(5), nil)
	newDatabase(t, store, r.project, r.org)
	addContainerApp(t, store, r.project, r.app)
	r.setApp("PAUSED")
	r.beside = creditPerson(t, store, name+"z")
	fundOrg(t, store, r.beside, "seed-"+name+"z", credits.FromDollars(5), nil)
	newDatabase(t, store, r.project+"-z", r.beside)
	r.sleptBefore(r.project + "-z")
	if slept {
		r.sleptBefore(r.project)
	}
	gate := gateOf(64000, 64*1024, 500, 50, true)
	gate.SetObserver(store.ObserveOrgUsage)
	store.SetPlanBudget(gate)
	return r
}

// sampleSoonAfterAStep looks for the end of a step more often, for the same five seconds: an hour is hundreds of steps.
// Only for a test that is not parallel itself; the wait is back once all its parts are done.
func sampleSoonAfterAStep(t *testing.T) {
	t.Helper()
	tries, every := postStepTries, postStepRetryEvery
	postStepTries, postStepRetryEvery = 1000, 5*time.Millisecond
	t.Cleanup(func() { postStepTries, postStepRetryEvery = tries, every })
}

// another gives the customer one more database, "b" or "c".
func (r *hourRig) another(name, status string) {
	newDatabase(r.t, r.store, r.project+"-"+name, r.org)
	mustExec(r.t, r.store, `UPDATE database_instances SET status = $2 WHERE project_id = $1`, r.project+"-"+name, status)
}

func (r *hourRig) setApp(status string) {
	mustExec(r.t, r.store, `UPDATE apps SET doc = jsonb_build_object('tier','STANDARD','replicas',2,'status',$3::text) WHERE project_id = $1 AND id = $2`, r.project, r.app, status)
	services, err := planbudget.OrgServices(context.Background(), r.store.db, r.org)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, service := range services {
		if runs := service.Size.CPUMilli > 0; service.Kind == planbudget.KindApp && runs != (status == "running") {
			r.t.Fatalf("the app is %s and holds %d CPU", status, service.Size.CPUMilli)
		}
	}
}

func (r *hourRig) sleptBefore(project string) {
	r.logOf(project, "asleep", -5*3600)
	r.logOf(project, "awake", -4*3600)
}

// of splits "b:PAUSING" into the project of the customer's database "b" and what happens to it; without a name it is
// the first one.
func (r *hourRig) of(event string) (project, what string) {
	if name, what, other := strings.Cut(event, ":"); other {
		return r.project + "-" + name, what
	}
	return r.project, event
}

func (r *hourRig) logOf(project, state string, second int) {
	mustExec(r.t, r.store, `INSERT INTO serverless_state_log (project_id, state, at) VALUES ($1, $2, date_bin('5 minutes', now(), TIMESTAMPTZ '2000-01-01') + make_interval(secs => $3))`, project, state, second)
}

func (r *hourRig) quiet() {
	for end := time.Now().Add(20 * time.Second); len(r.store.postStepSlots()) > 0; time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			r.t.Fatal("the sample after a step never ended")
		}
	}
}

func (r *hourRig) step(project, to string) {
	r.t.Helper()
	var from string
	if err := r.store.db.QueryRow(`SELECT status FROM database_instances WHERE project_id = $1`, project).Scan(&from); err != nil {
		r.t.Fatal(err)
	}
	if from == to {
		return
	}
	row := instanceRow(project, r.org)
	row.Status = to
	if err := r.store.UpdateIfStatus(row, from); err != nil {
		r.t.Fatalf("%s to %s: %v", from, to, err)
	}
	r.quiet()
}

func (r *hourRig) sample() {
	for _, org := range []string{r.org, r.beside} {
		if err := r.store.SampleOrg(context.Background(), org); err != nil {
			r.t.Fatal(err)
		}
	}
}

// While a slot is played, a second of it is written as a millisecond: every moment an event left stays behind the clock,
// as real ones do, also where the clock itself is set back a little. A reading of the clock is never that close to the
// slot's start (slot waits for that), so the two cannot be taken for one another.
const (
	playedSecond = time.Millisecond
	playedPart   = time.Second
)

// playedMoment is where a moment of the open slot stands once an event at this second is over: a clock reading is from
// that event, anything else was written before and stays.
func playedMoment(at, slot time.Time, second int) time.Time {
	if at.Sub(slot) < playedPart {
		return at
	}
	return slot.Add(time.Duration(second) * playedSecond)
}

// eventAt ends an event: what it left in the open slot is from this second.
func (r *hourRig) eventAt(second int) {
	r.t.Helper()
	open := r.clock().Truncate(meterSlot)
	r.moveMoments(func(slot, at time.Time) time.Time {
		if slot.Equal(open) {
			return playedMoment(at, slot, second)
		}
		return at
	})
	mustExec(r.t, r.store, `UPDATE usage_samples SET sampled_at = slot_start + make_interval(secs => $3) WHERE org_id = $1 AND slot_start = $2`, r.org, open, (time.Duration(second) * playedSecond).Seconds())
}

// slotIsPlayed gives the moments of the open slot their real distance from its start.
func (r *hourRig) slotIsPlayed() {
	r.t.Helper()
	open := r.clock().Truncate(meterSlot)
	r.moveMoments(func(slot, at time.Time) time.Time {
		if slot.Equal(open) {
			return slot.Add(at.Sub(slot) / playedSecond * time.Second)
		}
		return at
	})
}

// moveMoments rewrites every moment kept in the breakdowns of the customer's slots.
func (r *hourRig) moveMoments(moved func(slot, at time.Time) time.Time) {
	r.t.Helper()
	for slot, services := range r.breakdowns() {
		changed := false
		for _, service := range services {
			changed = moveRuns(service, func(at time.Time) time.Time { return moved(slot, at) }) || changed
		}
		if !changed {
			continue
		}
		raw, err := json.Marshal(services)
		if err != nil {
			r.t.Fatal(err)
		}
		mustExec(r.t, r.store, `UPDATE usage_samples SET breakdown = $3 WHERE org_id = $1 AND slot_start = $2`, r.org, slot, raw)
	}
}

func moveRuns(service map[string]any, moved func(time.Time) time.Time) (changed bool) {
	runs, _ := service["ran"].([]any)
	for _, run := range runs {
		run := run.(map[string]any)
		for _, key := range []string{"from", "to"} {
			text, _ := run[key].(string)
			if at, err := time.Parse(time.RFC3339Nano, text); err == nil {
				run[key], changed = moved(at).Format(time.RFC3339Nano), true
			}
		}
	}
	return changed
}

// The clock can read a whole second. That reading is from its event like any other one.
func TestAClockReadingOfAWholeSecondIsMovedToItsEvent(t *testing.T) {
	slot := time.Date(2026, 5, 4, 12, 35, 0, 0, time.UTC)
	for name, c := range map[string]struct{ at, want time.Duration }{
		"the start of the slot":                  {0, 0},
		"a reading with a fraction":              {122300 * time.Millisecond, 74 * playedSecond},
		"a reading of a whole second":            {122 * time.Second, 74 * playedSecond},
		"a moment an earlier event left":         {30 * playedSecond, 30 * playedSecond},
		"a reading of the second of its event":   {74 * time.Second, 74 * playedSecond},
		"the last second an event can stand for": {300 * playedSecond, 300 * playedSecond},
	} {
		service := map[string]any{"ran": []any{map[string]any{"from": slot.Add(c.at).Format(time.RFC3339Nano)}}}
		moveRuns(service, func(at time.Time) time.Time { return playedMoment(at, slot, 74) })
		if got, want := service["ran"].([]any)[0].(map[string]any)["from"], slot.Add(c.want).Format(time.RFC3339Nano); got != want {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
}

func (r *hourRig) breakdowns() map[time.Time][]map[string]any {
	r.t.Helper()
	rows, err := r.store.db.Query(`SELECT slot_start, breakdown FROM usage_samples WHERE org_id = $1`, r.org)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	found := map[time.Time][]map[string]any{}
	for rows.Next() {
		var slot time.Time
		var raw []byte
		if err := rows.Scan(&slot, &raw); err != nil {
			r.t.Fatal(err)
		}
		var services []map[string]any
		if err := json.Unmarshal(raw, &services); err != nil {
			r.t.Fatal(err)
		}
		found[slot] = services
	}
	return found
}

func (r *hourRig) clock() time.Time {
	r.t.Helper()
	now, err := r.store.MeterNow(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	return now
}

// slot plays one slot, "PAUSING@240 S@250", and moves everything recorded five minutes into the past.
func (r *hourRig) slot(events string) {
	r.t.Helper()
	for {
		if now := r.clock(); now.Sub(now.Truncate(meterSlot)) > 2*playedPart && now.Sub(now.Truncate(meterSlot)) < meterSlot-15*time.Second {
			break
		}
		time.Sleep(time.Second)
	}
	for _, event := range strings.Fields(events) {
		what, when, _ := strings.Cut(event, "@")
		second, _ := strconv.Atoi(when)
		project, what := r.of(what)
		switch what {
		case "S":
			r.sample()
		case "app-on", "app-off":
			r.setApp(map[string]string{"app-on": "running", "app-off": "PAUSED"}[what])
			r.sample()
		case "GONE":
			if err := r.store.Delete(project); err != nil {
				r.t.Fatal(err)
			}
		case "HALF":
			mustExec(r.t, r.store, `UPDATE database_instances SET reserved_cpu_milli = reserved_cpu_milli / 2 WHERE project_id = $1`, project)
		case "asleep", "awake":
			r.logOf(project, what, second)
		default:
			if lost, to, yes := strings.Cut(what, "-"); yes {
				r.losing(lost, project, to)
			} else {
				r.step(project, what)
			}
		}
		r.eventAt(second)
	}
	r.slotIsPlayed()
	r.fiveMinutesPass()
	r.played++
}

// fiveMinutesPass moves everything recorded five minutes into the past, as if the clock had gone over a slot's end.
func (r *hourRig) fiveMinutesPass() {
	r.t.Helper()
	r.moveMoments(func(_, at time.Time) time.Time { return at.Add(-meterSlot) })
	mustExec(r.t, r.store, `UPDATE usage_samples SET slot_start = slot_start - interval '1000 days' WHERE org_id IN ($1, $2)`, r.org, r.beside)
	mustExec(r.t, r.store, `UPDATE usage_samples SET slot_start = slot_start + interval '1000 days' - interval '5 minutes' WHERE org_id IN ($1, $2)`, r.org, r.beside)
	mustExec(r.t, r.store, `UPDATE serverless_state_log SET at = at - interval '5 minutes' WHERE project_id IN ($1, $1 || '-b')`, r.project)
}

// forgetTheSetup deletes what the setup itself sampled: a slot that ends before the first one is played is not part of it.
func (r *hourRig) forgetTheSetup() {
	r.t.Helper()
	r.quiet()
	mustExec(r.t, r.store, `DELETE FROM usage_samples WHERE org_id IN ($1, $2)`, r.org, r.beside)
}

// paid is the database compute of the customer's played slots, twelve at most, in minutes at full size.
func (r *hourRig) paid(org string) (minutes []string, total float64) {
	r.t.Helper()
	r.sample()
	rows, err := r.store.db.Query(`SELECT database_cpu_milli FROM usage_samples WHERE org_id = $1 ORDER BY slot_start LIMIT $2`, org, min(r.played, 12))
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var cpu int64
		if err := rows.Scan(&cpu); err != nil {
			r.t.Fatal(err)
		}
		minute := float64(cpu) * 5 / freeDatabaseCPU
		minutes, total = append(minutes, fmt.Sprintf("%.3g", minute)), total+minute
	}
	return minutes, total
}

func times(n int, pattern ...string) []string {
	var out []string
	for i := range n {
		out = append(out, pattern[i%len(pattern)])
	}
	return out
}

func after(first []string, rest ...string) []string { return append(first, rest...) }

type hourCase struct {
	name      string
	slept     bool
	slots     []string
	ran, most float64
}

// hourCases is an hour for every state a database can have when it is paused. ran is how long it was up, most what it may cost: at
// least what it ran, never more than an hour without a pause. An hour is billed 10 minutes after its end, so a thirteenth
// slot shows how the last pause ends; it is not counted. The customer beside it pays the full hour each time.
func hourCases() []hourCase {
	quick := "ACTIVE@20 S@30 PAUSING@280 PAUSED@284 RESUMING@290"
	across := "RESUMING@5 ACTIVE@17 S@30 PAUSING@290 PAUSED@294"
	return []hourCase{
		{"always on, no pause", false, times(12, "S@30"), 60, 60},
		{"has slept, no pause", true, times(12, "S@30"), 60, 60},
		{"always on, one pause", false, after(after(times(3, "S@30"), "S@30 PAUSING@120 PAUSED@124"), after(times(4, "S@30"), times(4, "RESUMING@1 ACTIVE@10 S@30", "S@30")...)...), 37, 40},
		{"has slept, one pause", true, after(after(times(3, "S@30"), "S@30 PAUSING@120 PAUSED@124"), after(times(4, "S@30"), times(4, "RESUMING@1 ACTIVE@10 S@30", "S@30")...)...), 36.67, 37},
		{"always on, a pause in every slot", false, times(13, quick), 53, 60},
		{"has slept, a pause in every slot", true, times(13, quick), 53, 60},
		{"has slept, resume in the next slot", true, times(13, across), 54, 60},
		{"always on, resume in the next slot", false, times(13, across), 54, 60},
		{"has slept, paused at the start, long backup", true, times(13, "ACTIVE@2 S@10 PAUSING@15 PAUSED@280 RESUMING@290"), 55, 60},
		{"always on, paused at the start, long backup", false, times(13, "ACTIVE@2 S@10 PAUSING@15 PAUSED@280 RESUMING@290"), 55, 60},
		{"has slept, backup of nine minutes, resumed at once", true, times(13, "S@10 PAUSING@15", "S@30 PAUSED@250 RESUMING@255 ACTIVE@267"), 58, 60},
		{"always on, backup of nine minutes, resumed at once", false, times(13, "S@10 PAUSING@15", "S@30 PAUSED@250 RESUMING@255 ACTIVE@267"), 58, 60},
		{"has slept, backup gives up, paused again", true, after([]string{"S@30 PAUSING@60"}, times(12, "S@30", "S@30 ACTIVE@60 PAUSING@65")...), 60, 60},
		{"always on, backup gives up, paused again", false, after([]string{"S@30 PAUSING@60"}, times(12, "S@30", "S@30 ACTIVE@60 PAUSING@65")...), 60, 60},
		{"has slept, a larger app beside it", true, times(13, "app-on@1 RESUMING@5 app-off@8 ACTIVE@17 S@30 PAUSING@290 PAUSED@294"), 54, 60},
		{"always on, an app starts beside the pause, backup gives up", false, times(13, "S@10 PAUSING@15 app-on@20", "S@30 ACTIVE@60 app-off@70"), 60, 60},
		{"two always on, one runs through its backup while the other resumes", false, times(13, "PAUSING@10 b:RESUMING@15 b:ACTIVE@27 S@30 PAUSED@290", "b:PAUSING@10 RESUMING@15 ACTIVE@27 S@30 b:PAUSED@290"), 112, 120},
		{"two always on, both in a long backup in turn", false, times(13, "PAUSING@6 b:RESUMING@9 b:ACTIVE@19 S@30 b:PAUSING@98 PAUSED@275 RESUMING@287 b:PAUSED@296 ACTIVE@297"), 110, 120},
		{"two always on, both backups of two minutes in turn", false, times(13, "PAUSING@6 b:RESUMING@9 b:ACTIVE@19 S@30 b:PAUSING@120 PAUSED@126 RESUMING@230 b:PAUSED@240 ACTIVE@242"), 80, 120},
		{"two always on, both backups give up in turn", false, after([]string{"b:RESUMING@1 b:ACTIVE@2 PAUSING@3 b:PAUSING@100"}, times(12, "S@30", "S@30 ACTIVE@60 PAUSING@65 b:ACTIVE@160 b:PAUSING@165")...), 119.9, 120},
		{"two always on, the second starts after the first is billed", false, times(13, "b:ACTIVE@2 S@5 b:PAUSING@140 ACTIVE@198 b:PAUSED@290 PAUSING@291 PAUSED@294 b:RESUMING@295 RESUMING@296"), 76, 120},
		{"one has slept, one always on, in turn", true, times(13, "PAUSING@6 b:RESUMING@9 b:ACTIVE@19 S@30 b:PAUSING@98 PAUSED@275 RESUMING@287 b:PAUSED@296 ACTIVE@297"), 110, 120},
		{"three always on, long backups in turn", false, times(13, "PAUSING@6 b:RESUMING@9 b:ACTIVE@19 c:RESUMING@20 c:ACTIVE@31 S@40 b:PAUSING@98 c:PAUSING@150 PAUSED@275 RESUMING@280 b:PAUSED@285 c:PAUSED@290 ACTIVE@297"), 160.2, 180},
		{"three always on, one after the other", false, times(13, "PAUSING@90 PAUSED@94 b:RESUMING@95 b:ACTIVE@100 S@110 b:PAUSING@180 b:PAUSED@184 c:RESUMING@185 c:ACTIVE@190 c:PAUSING@280 c:PAUSED@284 RESUMING@285 ACTIVE@295"), 54, 60.7},
		{"asleep, no pause", true, after([]string{"asleep@0 S@30"}, times(11, "S@30")...), 0, 0},
		{"asleep, one pause, its route is dropped", true, after([]string{"asleep@0 S@30 PAUSING@60 awake@62 PAUSED@64"}, times(11, "S@30")...), 0, 0},
		{"being created, then runs", false, after([]string{"PROVISIONING@0 S@30"}, after(times(10, "S@30"), "ACTIVE@5 S@30")...), 5, 10},
		{"hangs in PAUSING", false, after([]string{"S@30 PAUSING@60"}, times(11, "S@30")...), 1, 5},
		{"has slept, hangs in PAUSING", true, after([]string{"S@30 PAUSING@60"}, times(11, "S@30")...), 1, 5},
		{"hangs in RESUMING", false, after([]string{"S@30 PAUSING@60 PAUSED@64 RESUMING@70"}, times(11, "S@30")...), 1, 5},
		{"deleted and taken back in every slot", true, times(13, "ACTIVE@20 S@30 PAUSING@280 PENDING_DELETION@284 RESUMING@290"), 53, 60},
		{"has slept, back for 82 seconds in one slot", true, after(after([]string{"asleep@0 S@10 PAUSING@15 awake@16 PAUSED@20"}, times(4, "S@30")...), after([]string{"S@30 RESUMING@180 ACTIVE@192 PAUSING@270 PAUSED@274"}, times(6, "S@30")...)...), 1.3, 1.37},
		{"has slept, back twice in one slot", true, after(after([]string{"asleep@0 S@10 PAUSING@15 awake@16 PAUSED@20"}, times(4, "S@30")...), after([]string{"S@30 RESUMING@10 ACTIVE@22 PAUSING@60 PAUSED@64 RESUMING@200 ACTIVE@212 PAUSING@280 PAUSED@284"}, times(6, "S@30")...)...), 1.77, 1.9},
		{"asleep, deleted, then deleted at once", true, after([]string{"asleep@0 S@30 PAUSING@280 awake@281 PENDING_DELETION@284", "S@30 GONE@60 S@70"}, times(10, "S@30")...), 0, 0},
	}
}

func TestAnHourWithPausesCostsWhatItRan(t *testing.T) {
	sampleSoonAfterAStep(t)
	for i, c := range hourCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newHourRig(t, fmt.Sprintf("hr%d", i), c.slept)
			r.play(c.slots)
			r.costs(c)
		})
	}
}

// costs checks the hour that was played: never less than the databases ran, never more than the row allows.
func (r *hourRig) costs(c hourCase) {
	r.t.Helper()
	minutes, total := r.paid(r.org)
	r.t.Logf("RESULT | %s | ran %.0f | paid %.1f | %s |", c.name, c.ran, total, strings.Join(minutes, " "))
	if total < c.ran-0.1 || total > c.most+0.1 {
		r.t.Errorf("paid %.1f minutes, ran %.0f, at most %.0f", total, c.ran, c.most)
	}
	if minutes, total := r.paid(r.beside); total != 60 {
		r.t.Errorf("the other customer paid %.1f minutes of 60: %v", total, minutes)
	}
}

// play plays slots one after the other; a database "b" or "c" the first one names is there, paused.
func (r *hourRig) play(slots []string) {
	r.t.Helper()
	r.databasesOf(slots[0])
	r.playSlots(slots)
}

func (r *hourRig) databasesOf(events string) {
	r.t.Helper()
	for _, name := range []string{"b", "c"} {
		if strings.Contains(events, name+":") {
			r.another(name, "PAUSED")
		}
	}
}

func (r *hourRig) playSlots(slots []string) {
	r.t.Helper()
	r.forgetTheSetup()
	for _, events := range slots {
		r.slot(events)
	}
}

// Every order of the steps of two databases that both go through a pause, and of three that go through half of one, one
// order in each slot, on the real row: it costs what the same clicks cost in played, which knows what ran.
func TestTheRowPaysEveryOrderOfPauses(t *testing.T) {
	sampleSoonAfterAStep(t)
	for i, c := range []struct {
		databases, steps, start int
		slept                   bool
	}{{2, 4, 0b0000, false}, {2, 4, 0b1000, false}, {2, 4, 0b0010, true}, {2, 4, 0b0111, true}, {3, 2, 0b000000, false}, {3, 2, 0b100100, false}, {3, 2, 0b001000, true}, {3, 2, 0b110110, true}} {
		all := orders(c.databases, c.steps)
		half := (len(all) + 1) / 2
		for part, some := range [][][]int{all[:half], all[half:]} {
			t.Run(fmt.Sprintf("%d databases from %b, part %d", c.databases, c.start, part), func(t *testing.T) {
				t.Parallel()
				playOnTheRow(t, fmt.Sprintf("or%d%d", i, part), some, c.databases, c.steps, c.start, c.slept)
			})
		}
	}
}

func playOnTheRow(t *testing.T, name string, all [][]int, databases, steps, start int, slept bool) {
	r, p := newHourRig(t, name, slept), &played{}
	state := make([]int, databases)
	for i, prefix := range []string{"", "b", "c"}[:databases] {
		state[i] = start >> (2 * i) & 3
		p.databases = append(p.databases, &playedDatabase{name: prefix, status: roundOfAPause[state[i]], cpu: freeDatabaseCPU, slept: slept && i == 0})
		if i > 0 {
			r.another(prefix, roundOfAPause[state[i]])
		} else {
			mustExec(t, r.store, `UPDATE database_instances SET status = $2 WHERE project_id = $1`, r.project, roundOfAPause[state[i]])
		}
	}
	r.forgetTheSetup()
	gap := slotSeconds / (databases*steps + 2)
	for slot, order := range all {
		events := "S@1"
		p.sample(slot*slotSeconds + 1)
		for i, d := range order {
			state[d] = (state[d] + 1) % len(roundOfAPause)
			to, at := roundOfAPause[state[d]], (i+1)*gap
			events += fmt.Sprintf(" %s@%d", strings.TrimPrefix(p.databases[d].name+":"+to, ":"), at)
			p.change(p.databases[d], slot*slotSeconds+at, to, freeDatabaseCPU)
		}
		r.slot(events)
	}
	for _, d := range p.databases {
		p.closeSpan(d, len(all)*slotSeconds)
	}
	p.sample(len(all)*slotSeconds + 1)
	r.sample()
	if err := p.check(len(all) - 3); err != nil {
		t.Error(err)
	}
	r.paysAs(all, p)
}

// paysAs compares every slot of the row with the played customer; the customer beside it pays each slot in full.
func (r *hourRig) paysAs(all [][]int, p *played) {
	r.t.Helper()
	for slot, cpu := range r.slotsOf(r.org)[:len(all)] {
		if cpu != p.rows[slot].cpu {
			r.t.Errorf("slot %d, order %v: the row pays %d CPU, played %d", slot, all[slot], cpu, p.rows[slot].cpu)
		}
	}
	for slot, cpu := range r.slotsOf(r.beside)[:len(all)] {
		if cpu != freeDatabaseCPU {
			r.t.Errorf("slot %d: the other customer pays %d CPU", slot, cpu)
		}
	}
}

func (r *hourRig) slotsOf(org string) (cpu []int64) {
	r.t.Helper()
	rows, err := r.store.db.Query(`SELECT database_cpu_milli FROM usage_samples WHERE org_id = $1 ORDER BY slot_start`, org)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var one int64
		if err := rows.Scan(&one); err != nil {
			r.t.Fatal(err)
		}
		cpu = append(cpu, one)
	}
	return cpu
}

// takesTurns is a slot in which two databases run one after the other.
const takesTurns = "ACTIVE@10 S@30 PAUSING@100 PAUSED@104 b:RESUMING@105 b:ACTIVE@115 b:PAUSING@280 b:PAUSED@284 RESUMING@290"

// The end of a slot may pass at any moment of a test: after the setup, and between the last slot and the count. The
// customer's bill never depends on it, for it asks for the slots between two moments; the count must not either.
func TestASlotThatEndsBesideThePlayedOnesIsNotCounted(t *testing.T) {
	sampleSoonAfterAStep(t)
	for name, c := range map[string]struct{ setup, count bool }{
		"after the setup":  {setup: true},
		"before the count": {count: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newHourRig(t, "en"+strings.Fields(name)[0], false)
			slots := times(5, takesTurns)
			r.databasesOf(slots[0])
			r.quiet()
			if c.setup {
				r.fiveMinutesPass()
			}
			r.playSlots(slots)
			if c.count {
				r.step(r.project, "ACTIVE")
				r.sample()
				r.fiveMinutesPass()
			}
			minutes, total := r.paid(r.org)
			if total != 25 {
				t.Errorf("five slots cost %.1f minutes, want 25: %v", total, minutes)
			}
			if billed := r.billed(); billed != 25 {
				t.Errorf("the bill of the five slots is %.1f minutes, want 25", billed)
			}
		})
	}
}

// billed is what the customer's bill reads for the five slots from the first one on, in minutes at full size.
func (r *hourRig) billed() (minutes float64) {
	r.t.Helper()
	var from time.Time
	if err := r.store.db.QueryRow(`SELECT min(slot_start) FROM usage_samples WHERE org_id = $1`, r.org).Scan(&from); err != nil {
		r.t.Fatal(err)
	}
	slots, err := r.store.UsageSlots(context.Background(), r.org, from, from.Add(5*meterSlot))
	if err != nil {
		r.t.Fatal(err)
	}
	for _, slot := range slots {
		minutes += float64(slot.Database.CPUMilli) * 5 / freeDatabaseCPU
	}
	return minutes
}

// A closed slot waits because of what it holds, not because something in it is called "ran" or "full": settled again
// without its runs, a slot in which two databases took turns would cost more each time.
func TestANameNeverMakesASettledSlotDearer(t *testing.T) {
	sampleSoonAfterAStep(t)
	for i, name := range []string{"shop", "ran", "full"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newHourRig(t, fmt.Sprintf("nm%d", i), false)
			mustExec(t, r.store, `UPDATE apps SET name = $2 WHERE project_id = $1`, r.project, name)
			r.play(times(5, takesTurns))
			if minutes, total := r.paid(r.org); total != 25 {
				t.Errorf("five slots cost %.1f minutes, want 25: %v", total, minutes)
			}
		})
	}
}
