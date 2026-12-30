package querycount

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func message(kind string, body string) []byte {
	out := append([]byte(kind), make([]byte, 4)...)
	binary.BigEndian.PutUint32(out[len(kind):], uint32(len(body)+4))
	return append(out, body...)
}

func TestForwardCountsStatementsAndPassesEverythingOn(t *testing.T) {
	sent := bytes.Join([][]byte{message("", "startup"), message("Q", "select 1"), message("P", "parse"), message("B", "bind"), message("E", "run"), message("S", "")}, nil)
	var received bytes.Buffer
	counter := &Counter{}

	_ = counter.forward(&received, bytes.NewReader(sent))

	if counter.Statements() != 2 {
		t.Fatalf("statements = %d, want 2", counter.Statements())
	}
	if !bytes.Equal(received.Bytes(), sent) {
		t.Fatal("the server did not get the bytes the client sent")
	}
}

func TestForwardStopsAtAMessageCutHalfwayOrOfAnImpossibleSize(t *testing.T) {
	huge := []byte{'Q', 0xff, 0xff, 0xff, 0xff}
	short := []byte{'Q', 0, 0, 0, 2}
	cut := message("Q", "select 1")[:7]
	for name, bad := range map[string][]byte{"huge": huge, "short": short, "cut": cut} {
		var received bytes.Buffer
		start := message("", "startup")
		err := (&Counter{}).forward(&received, bytes.NewReader(append(append([]byte{}, start...), bad...)))
		if err == nil || !bytes.Equal(received.Bytes(), start) {
			t.Errorf("%s: err = %v, passed on %d bytes", name, err, received.Len())
		}
	}
}
