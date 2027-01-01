package mysqlbinlog

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

const (
	testStart     = 1_798_143_956
	testCommitted = testStart + 14
)

// event is one binlog event: the 19-byte header, then body.
func event(kind byte, at uint32, body []byte) []byte {
	out := make([]byte, eventHeader, eventHeader+len(body))
	binary.LittleEndian.PutUint32(out, at)
	out[4] = kind
	binary.LittleEndian.PutUint32(out[9:], uint32(eventHeader+len(body)))
	return append(out, body...)
}

func gtidEvent(at uint32, committed int64) []byte {
	body := make([]byte, 49)
	micros := uint64(committed) * 1_000_000
	for i := range 7 {
		body[42+i] = byte(micros >> (8 * i))
	}
	return event(eventGTID, at, body)
}

// rowsEvent is a rows event of size bytes in all; last ends its statement.
func rowsEvent(at uint32, size int, last bool) []byte {
	body := make([]byte, size-eventHeader)
	if last {
		body[6] = 1
	}
	return event(31, at, body)
}

func binlogOf(events ...[]byte) []byte {
	return bytes.Join(append([][]byte{{0xfe, 'b', 'i', 'n'}}, events...), nil)
}

// compressed is the Transaction_payload event MySQL writes for events.
func compressed(t *testing.T, at uint32, events ...[]byte) []byte {
	t.Helper()
	encoder, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	plain := bytes.Join(events, nil)
	payload := encoder.EncodeAll(plain, nil)
	body := []byte{}
	field := func(kind byte, value uint64) {
		body = append(body, kind, 9, 0xfe)
		body = binary.LittleEndian.AppendUint64(body, value)
	}
	field(2, 0)
	field(3, uint64(len(plain)))
	field(1, uint64(len(payload)))
	body = append(body, 0)
	body = append(body, payload...)
	return event(eventPayload, at, append(body, 0, 0, 0, 0))
}

func scanned(t *testing.T, log []byte) []Statement {
	t.Helper()
	var found []Statement
	if err := Scan(bytes.NewReader(log), func(s Statement) { found = append(found, s) }, &Order{}); err != nil {
		t.Fatalf("scan: %v", err)
	}
	return found
}

func TestScanSumsTheRowsOfOneStatementAndStartsAgainAtTheNext(t *testing.T) {
	log := binlogOf(gtidEvent(testStart, testCommitted),
		event(eventTableMap, testStart, make([]byte, 30)),
		rowsEvent(testStart, 8000, false), rowsEvent(testStart, 8000, true),
		rowsEvent(testStart+1, 500, true))

	found := scanned(t, log)

	want := []Statement{
		{Bytes: 30 + eventHeader + 16000, At: time.Unix(testStart, 0).UTC(), Committed: time.Unix(testCommitted, 0).UTC()},
		{Bytes: 500, At: time.Unix(testStart, 0).UTC(), Committed: time.Unix(testCommitted, 0).UTC()},
	}
	if len(found) != 2 || found[0] != want[0] || found[1] != want[1] {
		t.Fatalf("statements = %+v, want %+v", found, want)
	}
}

// What the server applies is the unpacked change, not the bytes the log holds (EXC-1289).
func TestScanMeasuresACompressedTransactionUnpacked(t *testing.T) {
	log := binlogOf(gtidEvent(testStart, testCommitted),
		compressed(t, testStart, rowsEvent(testStart, 1<<20, false), rowsEvent(testStart, 1<<20, true)))

	found := scanned(t, log)

	if len(found) != 1 || found[0].Bytes != 2<<20 || !found[0].At.Equal(time.Unix(testStart, 0)) {
		t.Fatalf("statements = %+v (file of %d bytes), want one of 2 MiB", found, len(log))
	}
}

func TestScanMeasuresRowsThatNoStatementEndFollows(t *testing.T) {
	found := scanned(t, binlogOf(gtidEvent(testStart, testCommitted), rowsEvent(testStart, 4000, false)))
	if len(found) != 1 || found[0].Bytes != 4000 {
		t.Fatalf("statements = %+v", found)
	}
}

func TestScanRefusesALogItCannotReadToItsEnd(t *testing.T) {
	whole := binlogOf(gtidEvent(testStart, testCommitted), rowsEvent(testStart, 4000, true))
	for name, log := range map[string][]byte{
		"cut inside an event":  whole[:len(whole)-10],
		"cut inside a header":  whole[:len(whole)-3990],
		"not a binlog":         []byte("-- a dump"),
		"empty":                {},
		"an event too short":   binlogOf(make([]byte, eventHeader)),
		"a payload not packed": binlogOf(event(eventPayload, testStart, []byte{2, 1, 0, 1, 1, 9, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 0, 0, 0, 0})),
	} {
		if err := Scan(bytes.NewReader(log), func(Statement) {}, &Order{}); err == nil {
			t.Errorf("%s: scanned without an error", name)
		}
	}
}
