package main

import (
	"io"
	"net"
	"testing"
	"time"

	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"net/http"
	"net/http/httptest"
)

// A function call's body has the same time to arrive as any other small one.
func TestAFunctionBodyThatNeverEndsIsEnded(t *testing.T) {
	ended := make(chan error, 1)
	srv := httptest.NewServer(custommw.BodyDeadline(200 * time.Millisecond)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 16)
		for {
			if _, err := r.Body.Read(buf); err != nil {
				ended <- err
				return
			}
		}
	})))
	defer srv.Close()
	for _, path := range []string{"/functions/v1/p/f", "/functions/v1/p/http/f"} {
		conn := unfinishedPost(t, srv, path)
		select {
		case <-ended:
		case <-time.After(3 * time.Second):
			t.Errorf("%s: the body was still waited for", path)
		}
		conn.Close()
	}
}

func unfinishedPost(t *testing.T, srv *httptest.Server, path string) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, "POST "+path+" HTTP/1.1\r\nHost: x\r\nContent-Length: 1000\r\n\r\nx"); err != nil {
		t.Fatal(err)
	}
	return conn
}
