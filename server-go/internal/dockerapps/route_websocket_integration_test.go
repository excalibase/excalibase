//go:build integration

package dockerapps

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

var itCaddy = imagepull.Mirrored(testimages.Caddy211)

// The refusal block as the route writes it, on the Caddy the single host runs: a client that
// sends no Upgrade header but a Connection that asks for one, a tunnel and a CONNECT get 403 too.
func TestRealCaddyRefusesEveryProtocolSwitch(t *testing.T) {
	dir := t.TempDir()
	caddyfile := "{\n\tauto_https off\n}\n:18088 {\n" + denyWebSocketBlock + "\thandle {\n\t\trespond \"ok\" 200\n\t}\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "Caddyfile"), []byte(caddyfile), 0o644); err != nil {
		t.Fatal(err)
	}
	name := "excalibase-it-caddy-" + shortHash(time.Now().String(), 6)
	out, err := exec.Command("docker", "run", "-d", "--name", name, "-p", "127.0.0.1::18088", "-v", dir+":/etc/caddy:ro,z", itCaddy).CombinedOutput()
	if err != nil {
		t.Fatalf("start caddy: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", name).Run() })
	published, err := exec.Command("docker", "port", name, "18088/tcp").Output()
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + strings.TrimSpace(strings.Split(string(published), "\n")[0])
	status := func(method string, headers map[string]string) int {
		req, err := http.NewRequest(method, base+"/", nil)
		if err != nil {
			t.Fatal(err)
		}
		for key, value := range headers {
			req.Header.Set(key, value)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return -1
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}
	deadline := time.Now().Add(30 * time.Second)
	for status(http.MethodGet, nil) != http.StatusOK && time.Now().Before(deadline) {
		time.Sleep(300 * time.Millisecond)
	}
	if got := status(http.MethodGet, nil); got != http.StatusOK {
		t.Fatalf("a plain request must be served, got %d", got)
	}
	cases := map[string]struct {
		method  string
		headers map[string]string
	}{
		"websocket":                           {http.MethodGet, map[string]string{"Upgrade": "websocket", "Connection": "Upgrade"}},
		"h2c":                                 {http.MethodGet, map[string]string{"Upgrade": "h2c"}},
		"a tunnel":                            {http.MethodGet, map[string]string{"Upgrade": "x-tunnel"}},
		"an Upgrade header alone":             {http.MethodGet, map[string]string{"Upgrade": "anything"}},
		"Connection: upgrade with no Upgrade": {http.MethodGet, map[string]string{"Connection": "upgrade"}},
		"Connection among others":             {http.MethodGet, map[string]string{"Connection": "keep-alive, Upgrade"}},
		"CONNECT":                             {http.MethodConnect, nil},
	}
	for label, tc := range cases {
		if got := status(tc.method, tc.headers); got != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", label, got)
		}
	}
}
