package s3gateway_test

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/httplimit"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/s3gateway"
)

// EXC-1449: what an unfinished request holds here is bounded in size and in time, like on every other listener.
func TestTheGatewayBoundsRequestHeaders(t *testing.T) {
	control, err := s3gateway.NewHTTPControl("http://127.0.0.1:1", func() (string, error) { return "", nil })
	if err != nil {
		t.Fatal(err)
	}
	server := s3gateway.New(s3gateway.Config{
		Control: control, Failures: s3gateway.NewFailures(ratelimit.NewMemory(), 5, 8), Store: http.DefaultClient,
	}).HTTPServer("127.0.0.1:0")
	if server.ReadHeaderTimeout != httplimit.HeaderTime {
		t.Errorf("headers may take %s", server.ReadHeaderTimeout)
	}
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	server.ReadHeaderTimeout = 300 * time.Millisecond
	listener, err := net.Listen("tcp", server.Addr)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	send := func(text string) *bufio.Reader {
		t.Helper()
		conn, err := net.Dial("tcp", listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		// The server may refuse before all of it is taken.
		_, _ = io.WriteString(conn, text)
		return bufio.NewReader(conn)
	}
	start := "GET /b/k HTTP/1.1\r\nHost: s3.example.test\r\n"
	for name, c := range map[string]struct {
		size, want int
	}{"a customer's large headers": {httplimit.HeaderBytes / 2, http.StatusNoContent}, "far too large": {4 * httplimit.HeaderBytes, http.StatusRequestHeaderFieldsTooLarge}} {
		answer, err := http.ReadResponse(send(start+"X-Fill: "+strings.Repeat("a", c.size)+"\r\n\r\n"), nil)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		_ = answer.Body.Close()
		if answer.StatusCode != c.want {
			t.Errorf("%s: %d, want %d", name, answer.StatusCode, c.want)
		}
	}
	// A caller that never finishes its headers is let go.
	if _, err := io.ReadAll(send(start)); err != nil {
		t.Errorf("unfinished headers were still held: %v", err)
	}
}
