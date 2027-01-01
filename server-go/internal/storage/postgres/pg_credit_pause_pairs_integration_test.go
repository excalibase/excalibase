//go:build integration

package postgres

import (
	"fmt"
	"strings"
	"testing"
)

// Every row of the hour once more for a customer with two databases, in both orders: the second one does what the first
// one does in the same second, just after it or just before it, and the two together cost what both ran. Where a row
// has two databases already, they change places. The customer beside them pays the full hour each time.
func TestAnHourOfTwoDatabasesCostsWhatBothRan(t *testing.T) {
	sampleSoonAfterAStep(t)
	for i, c := range hourCases() {
		if namesB(c.slots) {
			t.Run(c.name+", the other way round", func(t *testing.T) {
				t.Parallel()
				r := newHourRig(t, fmt.Sprintf("ps%d", i), c.slept)
				r.startAs("PAUSED", "ACTIVE")
				r.playPair(c, swapped)
			})
			continue
		}
		c.ran, c.most = 2*c.ran, 2*c.most
		for order, both := range []func(string) string{firstThenB, bThenFirst} {
			t.Run(c.name+", "+[]string{"the first one first", "the second one first"}[order], func(t *testing.T) {
				t.Parallel()
				r := newHourRig(t, fmt.Sprintf("pt%d%d", i, order), c.slept)
				r.startAs("ACTIVE", "ACTIVE")
				if c.slept {
					r.sleptBefore(r.project + "-b")
				}
				r.playPair(c, both)
			})
		}
	}
}

func namesB(slots []string) bool { return strings.Contains(strings.Join(slots, " "), "b:") }

// startAs gives the customer its second database and forgets what the setup itself sampled.
func (r *hourRig) startAs(first, b string) {
	r.t.Helper()
	r.another("b", b)
	mustExec(r.t, r.store, `UPDATE database_instances SET status = $2 WHERE project_id = $1`, r.project, first)
	r.quiet()
}

// playPair plays the row with each event turned into those of both databases.
func (r *hourRig) playPair(c hourCase, both func(event string) string) {
	r.t.Helper()
	if strings.Contains(c.slots[0], "c:") {
		r.another("c", "PAUSED")
		r.quiet()
	}
	mustExec(r.t, r.store, `DELETE FROM usage_samples WHERE org_id IN ($1, $2)`, r.org, r.beside)
	for _, events := range c.slots {
		var turned []string
		for _, event := range strings.Fields(events) {
			if !ofTheCustomer(event) {
				event = both(event)
			}
			turned = append(turned, event)
		}
		r.slot(strings.Join(turned, " "))
	}
	r.costs(c)
}

// ofTheCustomer are the events that belong to no database: a regular sample, and the app that starts or stops.
func ofTheCustomer(event string) bool {
	return strings.HasPrefix(event, "S@") || strings.HasPrefix(event, "app-")
}

// markOfB stands before an event of the second database. It has a name because the check of the image names takes
// such a text with a plus behind it for an image.
const markOfB = "b:"

func firstThenB(event string) string { return event + " " + markOfB + event }
func bThenFirst(event string) string { return markOfB + event + " " + event }

func swapped(event string) string {
	if first, isB := strings.CutPrefix(event, markOfB); isB {
		return first
	}
	if strings.Contains(event, ":") {
		return event
	}
	return markOfB + event
}
