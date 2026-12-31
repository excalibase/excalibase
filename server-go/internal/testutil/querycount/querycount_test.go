package querycount

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"net/url"
	"runtime"
	"testing"
	"time"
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

// echoBehindRelay is a relay in front of a server that sends every byte back.
func echoBehindRelay(t *testing.T) (string, *Counter) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(conn, conn); _ = conn.Close() }()
		}
	}()
	relayed, counter := Relay(t, "postgres://u@"+listener.Addr().String()+"/db?sslmode=disable")
	parsed, err := url.Parse(relayed)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.Host, counter
}

// echoed sends a first message and waits for it to come back.
func echoed(address string) (net.Conn, error) {
	conn, err := net.Dial("tcp", address)
	if err != nil {
		return nil, err
	}
	sent := message("", "startup")
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write(sent); err != nil {
		return conn, err
	}
	_, err = io.ReadFull(conn, make([]byte, len(sent)))
	return conn, err
}

// The database is back once Heal returns: a cut that is still closing connections must not close one
// made after it.
func TestAConnectionMadeAfterHealIsNotClosedByTheCut(t *testing.T) {
	address, relay := echoBehindRelay(t)
	for round := range 20 {
		open := []net.Conn{}
		for range 100 {
			conn, err := echoed(address)
			if err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
			open = append(open, conn)
		}
		relay.CutAt(1)
		if _, err := open[0].Write(message("Q", "select 1")); err != nil {
			t.Fatal(err)
		}
		for !relay.Cut() {
			runtime.Gosched()
		}
		relay.Heal()
		after, err := echoed(address)
		if err != nil {
			t.Fatalf("round %d: a connection made after Heal: %v", round, err)
		}
		// The cut may still be closing; give it the time to reach this connection.
		time.Sleep(20 * time.Millisecond)
		if _, err := after.Write(message("S", "")); err != nil {
			t.Fatalf("round %d: the connection made after Heal ended: %v", round, err)
		}
		if _, err := io.ReadFull(after, make([]byte, 5)); err != nil {
			t.Fatalf("round %d: the connection made after Heal ended: %v", round, err)
		}
		for _, conn := range append(open, after) {
			_ = conn.Close()
		}
	}
}

// A lost answer is lost after the server has given it: however slow the server is, what the statement did is done.
func TestTheAnswerIsLostOnlyOnceTheServerHasGivenIt(t *testing.T) {
	const slow = 500 * time.Millisecond
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	done := make(chan struct{})
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		if _, err := io.ReadFull(conn, make([]byte, len(message("", "s"))+len(message("Q", "insert")))); err != nil {
			return
		}
		time.Sleep(slow)
		close(done)
		_, _ = conn.Write(message("C", "INSERT 0 1"))
		_, _ = io.Copy(io.Discard, conn)
	}()
	relayed, relay := Relay(t, "postgres://u@"+listener.Addr().String()+"/db?sslmode=disable")
	parsed, err := url.Parse(relayed)
	if err != nil {
		t.Fatal(err)
	}
	client, err := net.Dial("tcp", parsed.Host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	_ = client.SetDeadline(time.Now().Add(10 * time.Second))
	relay.LoseAnswerAt(1)
	// The first message of a connection has no type byte; the statement follows it.
	if _, err := client.Write(append(message("", "s"), message("Q", "insert")...)); err != nil {
		t.Fatal(err)
	}
	read, _ := io.ReadAll(client)
	select {
	case <-done:
	default:
		t.Error("the connection was dropped before the server had done the statement")
	}
	if len(read) != 0 || !relay.Cut() {
		t.Errorf("the answer was to be lost: %q, cut=%v", read, relay.Cut())
	}
}

// The save is found by what it is: other statements before it, a transaction that was rolled back and one that
// saves something else keep their answers.
func TestTheAnswerOfTheSaveIsLostWhereverItStands(t *testing.T) {
	address, relay := echoBehindRelay(t)
	for before := range 4 {
		conn, err := echoed(address)
		if err != nil {
			t.Fatal(err)
		}
		relay.LoseAnswerOfSave("INSERT INTO keys ")
		answered := func(kind, text string) bool {
			sent := message(kind, text)
			if _, err := conn.Write(sent); err != nil {
				return false
			}
			_, err := io.ReadFull(conn, make([]byte, len(sent)))
			return err == nil
		}
		kept := [][2]string{{"Q", "BEGIN"}, {"P", "INSERT INTO keys (id)"}, {"Q", "ROLLBACK"}, {"Q", "BEGIN"}, {"P", "INSERT INTO audit (id)"}, {"Q", "COMMIT"}}
		for range before {
			kept = append(kept, [2]string{"Q", "SELECT 1"})
		}
		for _, sent := range append(kept, [2]string{"Q", "BEGIN"}, [2]string{"P", "INSERT INTO keys (id)"}, [2]string{"E", ""}) {
			if !answered(sent[0], sent[1]) {
				t.Fatalf("%d statements before: %v lost its answer", before, sent)
			}
		}
		if answered("Q", "COMMIT") || !relay.Cut() {
			t.Errorf("%d statements before: the COMMIT of the save was answered, cut=%v", before, relay.Cut())
		}
		relay.Heal()
		_ = conn.Close()
	}
}
