package engineproxy

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const slowCreatePath = "/v1.47/containers/create?name=excalibase-p1-postgres"

// slowClient opens a create that promises a body and sends only a stub of it.
func slowClient(t *testing.T, address string) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_, err = fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: engine\r\nContent-Type: application/json\r\nContent-Length: 100000\r\n\r\n{\"Image\"", slowCreatePath)
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	return conn
}

func statusOf(t *testing.T, conn net.Conn, within time.Duration) int {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(within))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("no answer within %v: %v", within, err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

// A body that trickles in must not hold a body-check slot: two such clients would otherwise
// keep every create from being checked for as long as they cared to stay connected.
func TestASlowBodyIsCutOffAndFreesItsSlot(t *testing.T) {
	_, handler := newHandlerWith(t, testPolicy())
	handler.bodyReadTimeout = 200 * time.Millisecond
	server := httptest.NewServer(handler)
	t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	address := strings.TrimPrefix(server.URL, "http://")

	conn := slowClient(t, address)
	if got := statusOf(t, conn, 3*time.Second); got != http.StatusRequestTimeout {
		t.Fatalf("stalled body = %d, want 408", got)
	}
	if len(handler.bodyChecks) != 0 {
		t.Fatalf("%d body check slots are still held after the cut-off", len(handler.bodyChecks))
	}
}

// The deadline covers the whole body, so a client that keeps sending a byte at a time is cut off too.
func TestADrippedBodyIsCutOffAtTheDeadline(t *testing.T) {
	_, handler := newHandlerWith(t, testPolicy())
	handler.bodyReadTimeout = 300 * time.Millisecond
	server := httptest.NewServer(handler)
	t.Cleanup(func() { server.CloseClientConnections(); server.Close() })

	conn := slowClient(t, strings.TrimPrefix(server.URL, "http://"))
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Millisecond):
				if _, err := conn.Write([]byte(" ")); err != nil {
					return
				}
			}
		}
	}()
	if got := statusOf(t, conn, 3*time.Second); got != http.StatusRequestTimeout {
		t.Fatalf("dripped body = %d, want 408", got)
	}
}

// A body that arrives in time is unaffected.
func TestABodyInTimeIsChecked(t *testing.T) {
	engine, handler := newHandlerWith(t, testPolicy())
	handler.bodyReadTimeout = 2 * time.Second
	server := httptest.NewServer(handler)
	t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	resp, err := http.Post(server.URL+slowCreatePath, "application/json", strings.NewReader(string(createBody(t, nil))))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !engine.reached("POST /v1.47/containers/create") {
		t.Fatalf("create in time = %d, reached=%v", resp.StatusCode, engine.reached("POST /v1.47/containers/create"))
	}
}

// deadlineRecorder records the read deadlines the proxy sets on the connection.
type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (d *deadlineRecorder) SetReadDeadline(deadline time.Time) error {
	d.deadlines = append(d.deadlines, deadline)
	return nil
}

// The deadline belongs to the body alone: one left in place would end the connection's background
// read and cancel a create the engine is still working on, or a stream that follows.
func TestTheBodyDeadlineIsLiftedOnceTheBodyIsIn(t *testing.T) {
	_, handler := newHandlerWith(t, testPolicy())
	recorder := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	request := httptest.NewRequest(http.MethodPost, slowCreatePath, strings.NewReader(string(createBody(t, nil))))
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("create = %d, want forwarded", recorder.Code)
	}
	if len(recorder.deadlines) != 2 || recorder.deadlines[0].IsZero() || !recorder.deadlines[1].IsZero() {
		t.Fatalf("read deadlines set = %v, want one for the body, then none", recorder.deadlines)
	}
}
