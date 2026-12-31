package mysqlbinlog

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"
)

func sec(at int64) time.Time { return time.Unix(at, 0).UTC() }

func orderOf(t *testing.T, logs ...[]byte) *Order {
	t.Helper()
	order := &Order{}
	for _, log := range logs {
		if err := Scan(bytes.NewReader(log), func(Statement) {}, order); err != nil {
			t.Fatal(err)
		}
	}
	return order
}

// change is a transaction of one row whose events bear at.
func change(at uint32, committed int64) []byte {
	return bytes.Join([][]byte{gtidEvent(at, committed), event(eventQuery, at, make([]byte, 20)), rowsEvent(at, 100, true), event(16, at, make([]byte, 12))}, nil)
}

// takenOver is a transaction another server committed at original and this one at committed.
func takenOver(at uint32, original, committed int64) []byte {
	log := gtidEvent(at, committed)
	log[eventHeader+gtidRead-1] |= 0x80
	var micros [8]byte
	binary.LittleEndian.PutUint64(micros[:], uint64(original)*1_000_000)
	log = append(log, micros[:7]...)
	binary.LittleEndian.PutUint32(log[9:], uint32(len(log)))
	return bytes.Join([][]byte{log, rowsEvent(at, 100, true)}, nil)
}

func TestOrderOfALogTellsThePointsThatLoseAChange(t *testing.T) {
	const s = testStart
	mixed := bytes.Join([][]byte{gtidEvent(s+1, s+1), rowsEvent(s+1, 100, true), rowsEvent(s+500, 100, true), event(16, s+1, make([]byte, 12))}, nil)
	for name, tc := range map[string]struct {
		logs        [][]byte
		from, until int64 // both 0: every point can be stopped at
	}{
		"in order":                             {logs: [][]byte{binlogOf(change(s, s), change(s, s), change(s+9, s+9))}},
		"a long statement bears its start":     {logs: [][]byte{binlogOf(change(s+5, s+5), change(s, s+30), change(s+31, s+31))}},
		"rows with an earlier time":            {logs: [][]byte{binlogOf(change(s, s), change(1, s+3), change(s+9, s+9))}},
		"a change with a later time":           {logs: [][]byte{binlogOf(change(s, s), change(s+500, s+3), change(s+9, s+9))}, from: s + 3, until: s + 500},
		"only one row of it with a later time": {logs: [][]byte{binlogOf(mixed, change(s+9, s+9))}, from: s + 1, until: s + 500},
		"a row inside a compressed one":        {logs: [][]byte{binlogOf(gtidEvent(s+1, s+1), compressed(t, s+1, rowsEvent(s+500, 100, true)), change(s+9, s+9))}, from: s + 1, until: s + 500},
		"the change after it in the next log":  {logs: [][]byte{binlogOf(change(s+500, s+3)), binlogOf(change(s+9, s+9))}, from: s + 3, until: s + 500},
		"a clock put back between two logs":    {logs: [][]byte{binlogOf(change(s+100, s+100)), binlogOf(change(s, s))}, from: s, until: s + 100},
		"a log closed while its server lagged": {logs: [][]byte{binlogOf(takenOver(s, s, s+5), event(eventRotate, s+6, make([]byte, 20))), binlogOf(takenOver(s+2, s+2, s+7))}, from: s + 2, until: s + 6},
		"a log closed long after its change":   {logs: [][]byte{binlogOf(change(s, s), event(eventRotate, s+60, make([]byte, 20))), binlogOf(change(s+70, s+70))}},
		"a server that lags":                   {logs: [][]byte{binlogOf(takenOver(s, s, s+40), takenOver(s+1, s+1, s+41))}},
		"a tagged transaction, in order":       {logs: [][]byte{binlogOf(change(s, s), event(eventTaggedGTID, s+100, make([]byte, 60)), rowsEvent(s+100, 100, true), change(s+200, s+200))}},
		"another server's clock is ahead":      {logs: [][]byte{binlogOf(takenOver(s+3, s+3, s+1), takenOver(s+4, s+4, s+2))}},
	} {
		t.Run(name, func(t *testing.T) {
			order := orderOf(t, tc.logs...)
			for at := int64(s - 2); at < s+510; at++ {
				gap, found := order.Around(sec(at).Add(300 * time.Millisecond))
				if want := at > tc.from && at <= tc.until; found != want {
					t.Fatalf("second %d: found %v (%+v), want %v", at-s, found, gap, want)
				}
				if found && (!gap.From.Equal(sec(tc.from)) || !gap.Until.Equal(sec(tc.until))) {
					t.Fatalf("gap %+v", gap)
				}
			}
		})
	}
}

func TestOrderStaysSmallHoweverManyPointsAreLost(t *testing.T) {
	var log []byte
	for i := range uint32(3 * maxGaps) {
		at := testStart + 10*i
		log = append(log, change(at+3, int64(at))...)
	}
	order := orderOf(t, binlogOf(log))
	if len(order.Gaps) != maxGaps {
		t.Fatalf("%d gaps", len(order.Gaps))
	}
	if _, found := order.Around(sec(testStart + 10*(3*maxGaps-1) + 2)); !found {
		t.Fatal("the last lost point is not known")
	}
}

// Many logs together keep every lost point apart far past what one log may, and stay bounded too.
func TestOrderOfManyLogsKeepsTheirLostPointsApart(t *testing.T) {
	var order Order
	for i := range int64(maxJoinedGaps + 100) {
		at := testStart + 10*i
		order.Append(Order{Earliest: sec(at), Latest: sec(at + 3), Gaps: []Gap{{From: sec(at), Until: sec(at + 3)}}})
	}
	if len(order.Gaps) != maxJoinedGaps {
		t.Fatalf("%d gaps", len(order.Gaps))
	}
	for log, lost := range map[int64]bool{maxGaps: false, maxJoinedGaps - 2: false, maxJoinedGaps + 50: true} {
		if gap, found := order.Around(sec(testStart + 10*log + 5)); found != lost {
			t.Errorf("between logs %d and %d: found %v (%+v)", log, log+1, found, gap)
		}
	}
	if _, found := order.Around(sec(testStart + 10*(maxGaps+50) + 2)); !found {
		t.Error("a lost point is not known")
	}
}
