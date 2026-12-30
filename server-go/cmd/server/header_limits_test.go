package main

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
)

const (
	realHeader     = 32 << 10         // far above any header of ours, and what a customer's cookies may reach
	hugeHeader     = 200 << 10        // under Go's own default, which let it in
	headerPatience = 20 * time.Second // longer than a header may take, shorter than it could before
)

// listening serves every listener of the server on a port of its own, with a handler that reads the body.
func listening(t *testing.T) map[string]string {
	t.Helper()
	reads := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, strconv.Itoa(len(body)))
	})
	cfg := config.AppConfig{Port: "0", PublicPort: "0", StudioPort: "0"}
	public, internal := newListeners(cfg, reads)
	addresses := map[string]string{}
	for name, server := range map[string]*http.Server{"public": public, "in-cluster": internal, "studio": newStudioListener(cfg, reads)} {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func() { _ = server.Serve(listener) }()
		t.Cleanup(func() { _ = server.Close() })
		addresses[name] = listener.Addr().String()
	}
	return addresses
}

func dialed(t *testing.T, address, send string) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(headerPatience))
	// The server may refuse before all of it is taken.
	_, _ = io.WriteString(conn, send)
	return conn
}

func statusFor(t *testing.T, address string, header int) int {
	t.Helper()
	conn := dialed(t, address, "GET / HTTP/1.1\r\nHost: x\r\nCookie: "+strings.Repeat("a", header)+"\r\n\r\n")
	answer, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("header of %d bytes: %v", header, err)
	}
	_ = answer.Body.Close()
	return answer.StatusCode
}

// EXC-1449: headers are read before anybody is identified, so each listener bounds their size and time.
func TestEveryListenerBoundsTheSizeOfRequestHeaders(t *testing.T) {
	for name, address := range listening(t) {
		if got := statusFor(t, address, hugeHeader); got != http.StatusRequestHeaderFieldsTooLarge {
			t.Errorf("%s: a huge header answered %d", name, got)
		}
		// A client that stops in the middle, then an ordinary one with large real headers, and an empty one.
		_ = dialed(t, address, "GET / HTTP/1.1\r\nCookie: a").Close()
		for _, size := range []int{realHeader, 0} {
			if got := statusFor(t, address, size); got != http.StatusOK {
				t.Errorf("%s: a header of %d bytes answered %d", name, size, got)
			}
		}
	}
}

func TestEveryListenerEndsHeadersThatNeverFinishAndNotASlowBody(t *testing.T) {
	for name, address := range listening(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			endsUnfinishedHeaders(t, address)
		})
	}
}

// endsUnfinishedHeaders holds 50 headers that never end against one upload whose body is slow.
func endsUnfinishedHeaders(t *testing.T, address string) {
	t.Helper()
	unfinished := []net.Conn{}
	for range 50 {
		unfinished = append(unfinished, dialed(t, address, "GET / HTTP/1.1\r\nHost: x\r\nCookie: "+strings.Repeat("a", 1024)))
	}
	upload := dialed(t, address, "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 2\r\n\r\na")
	for _, conn := range unfinished {
		if _, err := io.ReadAll(conn); err != nil {
			t.Fatalf("headers that never end are still held after %s: %v", headerPatience, err)
		}
	}
	// The headers' time is long over; the body is still welcome.
	_ = upload.SetDeadline(time.Now().Add(headerPatience))
	_, _ = io.WriteString(upload, "b")
	answer, err := http.ReadResponse(bufio.NewReader(upload), nil)
	if err != nil {
		t.Fatalf("slow body: %v", err)
	}
	defer func() { _ = answer.Body.Close() }()
	if got, _ := io.ReadAll(answer.Body); answer.StatusCode != http.StatusOK || string(got) != "2" {
		t.Errorf("slow body: %d %q", answer.StatusCode, got)
	}
}
