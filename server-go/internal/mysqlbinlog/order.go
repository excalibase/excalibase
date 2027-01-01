package mysqlbinlog

import "time"

const (
	eventStop        = 3
	eventRotate      = 4
	eventFormat      = 15
	eventHeartbeat   = 27
	eventEarlierSets = 35

	// maxGaps bounds what one log's Order holds; past it, neighbours become one.
	maxGaps = 1000
	// maxJoinedGaps bounds what many logs hold together: a copy a second behind leaves one at the end of each log.
	maxJoinedGaps = 20 * maxGaps
)

// Gap is the points in time, whole seconds after From up to Until, that a
// replay cannot stop at without leaving out a change committed before them.
type Gap struct {
	From  time.Time `json:"from"`
	Until time.Time `json:"until"`
}

// Order is how the times a log's events bear fit the times its transactions
// were committed at. A replay ends at the first event that bears its stop time.
type Order struct {
	// Latest is the latest time an event bears, Earliest the earliest commit.
	Latest   time.Time `json:"latest"`
	Earliest time.Time `json:"earliest"`
	Gaps     []Gap     `json:"gaps"`
}

// Append adds the log that follows.
func (o *Order) Append(next Order) {
	if !next.Earliest.IsZero() {
		o.committed(next.Earliest, maxJoinedGaps)
	}
	for _, gap := range next.Gaps {
		o.add(gap, maxJoinedGaps)
	}
	o.bears(next.Latest)
}

// Around is the points around at that cannot be stopped at, false when at can.
func (o *Order) Around(at time.Time) (Gap, bool) {
	at = at.Truncate(time.Second)
	var around Gap
	found := false
	for _, gap := range o.Gaps {
		if gap.From.Before(at) && !gap.Until.Before(at) {
			around, found = gap, true
			break
		}
	}
	for grew := found; grew; {
		grew = false
		for _, gap := range o.Gaps {
			if wider := joined(around, gap); touch(around, gap) && wider != around {
				around, grew = wider, true
			}
		}
	}
	return around, found
}

func touch(a, b Gap) bool { return !b.From.After(a.Until) && !b.Until.Before(a.From) }

func (o *Order) bears(at time.Time) {
	if at.After(o.Latest) {
		o.Latest = at
	}
}

// committed is a change committed at when, after every event so far.
func (o *Order) committed(when time.Time, most int) {
	if o.Earliest.IsZero() || when.Before(o.Earliest) {
		o.Earliest = when
	}
	if o.Latest.After(when) {
		o.add(Gap{From: when, Until: o.Latest}, most)
	}
}

func (o *Order) add(gap Gap, most int) {
	last := len(o.Gaps) - 1
	if last >= 0 && (len(o.Gaps) >= most || touch(o.Gaps[last], gap)) {
		o.Gaps[last] = joined(o.Gaps[last], gap)
		return
	}
	o.Gaps = append(o.Gaps, gap)
}

func joined(a, b Gap) Gap {
	if b.From.Before(a.From) {
		a.From = b.From
	}
	if b.Until.After(a.Until) {
		a.Until = b.Until
	}
	return a
}
