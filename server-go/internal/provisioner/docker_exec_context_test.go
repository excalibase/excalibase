package provisioner

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

// EXC-1371: a command that never ends must not hold its caller past the
// caller's context. The engine's attached stream does not watch it by itself.
func TestExecInContainerStdinEndsWithItsContext(t *testing.T) {
	release := make(chan struct{})
	version := regexp.MustCompile(`^/v[0-9.]+`)
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch path := version.ReplaceAllString(r.URL.Path, ""); {
		case path == "/_ping":
			w.Header().Set("Api-Version", "1.41")
		case strings.HasSuffix(path, "/exec"):
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"Id":"e1"}`))
		case path == "/exec/e1/start":
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = conn.Write([]byte("HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.raw-stream\r\n" +
				"Connection: Upgrade\r\nUpgrade: tcp\r\n\r\n"))
			<-release // the command never ends
		}
	}))
	defer engine.Close()
	defer close(release)
	docker, err := NewRealDockerClient(DockerClientOptions{Host: "tcp://" + engine.Listener.Addr().String()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	returned := make(chan error, 1)
	go func() {
		_, err := docker.ExecInContainerStdin(ctx, "c1", []string{"psql"}, "SELECT 1;\n")
		returned <- err
	}()

	select {
	case err := <-returned:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still waiting after its context ended")
	}
}
