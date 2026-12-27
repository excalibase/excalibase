package provisioner

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/pkg/stdcopy"
)

// scriptExecAPI answers an exec fed through stdin: it prints what it was sent and ends, or, hanging, never does.
func scriptExecAPI(t *testing.T, hanging bool) *RealDockerClient {
	t.Helper()
	version := regexp.MustCompile(`^/v[0-9.]+`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch version.ReplaceAllString(r.URL.Path, "") {
		case "/_ping":
			w.Header().Set("Api-Version", "1.41")
		case "/containers/c1/exec":
			_ = json.NewEncoder(w).Encode(map[string]string{"Id": "e1"})
		case "/exec/e1/start":
			_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, r.ContentLength))
			conn, buffered, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			_, _ = io.WriteString(conn, "HTTP/1.1 101 UPGRADED\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
			sent, _ := io.ReadAll(buffered)
			if hanging {
				<-t.Context().Done()
				return
			}
			_, _ = stdcopy.NewStdWriter(conn, stdcopy.Stdout).Write(sent)
		case "/exec/e1/json":
			_ = json.NewEncoder(w).Encode(map[string]any{"Running": false, "ExitCode": 0})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	c, err := NewRealDockerClient(DockerClientOptions{Host: "tcp://" + strings.TrimPrefix(srv.URL, "http://")})
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	return c
}

// EXC-1284: a command that never ends does not hold its caller past the caller's own context.
func TestExecInContainerStdinGivesUpWithItsContext(t *testing.T) {
	out, err := scriptExecAPI(t, false).ExecInContainerStdin(t.Context(), "c1", []string{"sh", "-s"}, "echo done\n")
	if err != nil || out != "echo done\n" {
		t.Fatalf("a command that ends: %q %v", out, err)
	}
	client := scriptExecAPI(t, true)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := client.ExecInContainerStdin(ctx, "c1", []string{"sh", "-s"}, "sleep 40\n")
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a command that does not end: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("still waiting after its context ended")
	}
}
