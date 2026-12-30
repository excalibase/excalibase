package middleware

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// oneRoom has space for one body of 100 bytes and no more.
var oneRoom = BodyRoom{PerAddress: 100, InAll: 100, Largest: 100}

func sameAddress(*http.Request) string { return "a" }

func post(served http.Handler, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	served.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
	return w
}

var hundred = strings.Repeat("x", 100)

// The room is held after the body is in, until the request ends.
func TestBodyRoomIsHeldUntilTheRequestEnds(t *testing.T) {
	read, release := make(chan struct{}), make(chan struct{})
	served := LimitBodyBytesInProgress(oneRoom, sameAddress)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		if r.URL.Path == "/wait" {
			close(read)
			<-release
		}
	}))
	done := make(chan struct{})
	go func() { defer close(done); post(served, "/wait", hundred) }()
	<-read
	if got := post(served, "/", hundred).Code; got != http.StatusServiceUnavailable {
		t.Errorf("beside a call whose body is in and that still runs: %d", got)
	}
	close(release)
	<-done
	if got := post(served, "/", hundred).Code; got != http.StatusOK {
		t.Errorf("a call of the largest size afterwards: %d", got)
	}
}

func TestBodyRoomIsGivenBackByAHandlerThatPanics(t *testing.T) {
	served := LimitBodyBytesInProgress(oneRoom, sameAddress)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/panic" {
			panic("handler")
		}
	}))
	func() {
		defer func() { _ = recover() }()
		post(served, "/panic", hundred)
	}()
	if got := post(served, "/", hundred).Code; got != http.StatusOK {
		t.Errorf("after a panic: %d", got)
	}
}

// Many at the same moment never hold more than there is room for, and all of it comes back.
func TestBodyRoomAtTheSameMoment(t *testing.T) {
	var inside, most atomic.Int32
	served := LimitBodyBytesInProgress(BodyRoom{PerAddress: 500, InAll: 500, Largest: 100}, sameAddress)(
		http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			now := inside.Add(1)
			keepHighest(&most, now)
			time.Sleep(time.Millisecond)
			inside.Add(-1)
			_, _ = io.ReadAll(r.Body)
		}))
	var group sync.WaitGroup
	for range 200 {
		group.Add(1)
		go func() { defer group.Done(); post(served, "/", hundred) }()
	}
	group.Wait()
	if most.Load() > 5 {
		t.Errorf("%d bodies of 100 bytes held in room for 500", most.Load())
	}
	for range 10 {
		if got := post(served, "/", hundred).Code; got != http.StatusOK {
			t.Fatalf("afterwards: %d", got)
		}
	}
}

func TestSmallBodiesMayUseTheExtraRoom(t *testing.T) {
	room := BodyRoom{InAll: 0, PerAddress: 0, Small: 10, SmallPerAddress: 10, SmallInAll: 10, Largest: 100}
	served := LimitBodyBytesInProgress(room, sameAddress)(http.NotFoundHandler())
	if got := post(served, "/", "0123456789").Code; got != http.StatusNotFound {
		t.Errorf("a small body: %d", got)
	}
	if got := post(served, "/", "0123456789x").Code; got != http.StatusServiceUnavailable {
		t.Errorf("a byte more than small: %d", got)
	}
}

var noRoom = BodyRoom{Largest: 1 << 20}

// A refused caller still sending gets the whole answer, never a cut line.
func TestARefusedUploaderReadsTheAnswer(t *testing.T) {
	srv := httptest.NewServer(LimitBodyBytesInProgress(noRoom, sameAddress)(http.NotFoundHandler()))
	defer srv.Close()
	for range 20 {
		res, err := http.Post(srv.URL, "application/octet-stream", bytes.NewReader(make([]byte, 1<<20)))
		if err != nil {
			t.Fatalf("cut: %v", err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != http.StatusServiceUnavailable || res.Header.Get("Retry-After") == "" || len(body) == 0 {
			t.Fatalf("%d %v %q %v", res.StatusCode, res.Header, body, err)
		}
	}
}

func unfinished(t *testing.T, srv *httptest.Server) (net.Conn, int) {
	t.Helper()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(conn, "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 1000\r\n\r\nx"); err != nil {
		t.Fatal(err)
	}
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return conn, res.StatusCode
}

// Past the number read out at once, a refused caller is still answered and then dropped.
func TestMoreRefusalsThanAreReadOutAreStillAnswered(t *testing.T) {
	srv := httptest.NewServer(LimitBodyBytesInProgress(noRoom, sameAddress)(http.NotFoundHandler()))
	defer srv.Close()
	for range refusalsReadOut {
		unfinished(t, srv)
	}
	conn, code := unfinished(t, srv)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("one too many: %d", code)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Read(make([]byte, 1024)); err != nil && err != io.EOF {
		if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
			t.Error("its connection was kept")
		}
	}
}

// A writer that cannot read and answer at once is refused all the same.
func TestARefusalOnAPlainWriter(t *testing.T) {
	got := post(LimitBodyBytesInProgress(noRoom, sameAddress)(http.NotFoundHandler()), "/", "x")
	if got.Code != http.StatusServiceUnavailable || got.Header().Get("Retry-After") == "" {
		t.Errorf("%d %v", got.Code, got.Header())
	}
}

func keepHighest(most *atomic.Int32, now int32) {
	seen := most.Load()
	for now > seen && !most.CompareAndSwap(seen, now) {
		seen = most.Load()
	}
}
