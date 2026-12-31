//go:build integration

package dockerapps

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

const (
	caddyCanaryHost = "web.example.test"
	caddyCanaryV1   = "nginx/1.27"
	caddyCanaryV2   = "nginx/1.28"
	// caddyCanaryWorkers each have one request under way at most.
	caddyCanaryWorkers = 4
	// caddyCanaryPace keeps each worker near 100 requests a second: a busy app, not a benchmark. Far harder, a
	// reload of the edge itself drops the odd request whatever the route says, which is no canary's doing.
	caddyCanaryPace = 10 * time.Millisecond
)

// caddyCanaryLab is the single host's edge as provisioning runs it: the Caddy image, --watch on the routes
// directory, and app containers on one network, reached by the names the route file gives.
type caddyCanaryLab struct {
	t       *testing.T
	network string
	dir     string
	// appConfig is the one nginx config every copy mounts.
	appConfig string
	base      string
	prefix    string
	made      []string
	// dropped counts connections the edge closed unanswered.
	dropped atomic.Int32
}

// caddyReloadDrops is how many connections the edge may close unanswered in one run, and be asked again. Its reloads
// drop a few with nothing removed: 3 in a run were the most seen, so more than twice that is something else.
const caddyReloadDrops = 6

func startCaddyCanaryLab(t *testing.T) *caddyCanaryLab {
	t.Helper()
	tag := shortHash(time.Now().String(), 8)
	lab := &caddyCanaryLab{t: t, network: "excalibase-it-canary-" + tag, dir: t.TempDir(), appConfig: writeAppConfig(t), prefix: "excalibase-app-" + shortHash(tag, 12) + "-"}
	lab.docker("network", "create", lab.network)
	t.Cleanup(func() {
		for _, name := range lab.made {
			_ = exec.Command("docker", "rm", "-f", name).Run()
		}
		_ = exec.Command("docker", "network", "rm", lab.network).Run()
	})
	return lab
}

func (l *caddyCanaryLab) docker(args ...string) string {
	l.t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		l.t.Fatalf("docker %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// app starts one copy of a version, named as provisioning names app containers, and answers once it serves: the
// product routes a copy only after its probe answered.
func (l *caddyCanaryLab) app(version, image string, replica int) string {
	l.t.Helper()
	name := l.prefix + shortHash(version, 8) + "-" + string(rune('0'+replica))
	l.run(name, image)
	if err := l.listening(name, 30*time.Second); err != nil {
		l.t.Fatal(err)
	}
	return name
}

func (l *caddyCanaryLab) run(name, image string) {
	l.t.Helper()
	l.docker("run", "-d", "--name", name, "--network", l.network, "-v", l.appConfig+":/etc/nginx/conf.d/default.conf:ro,z", imagepull.Mirrored(image))
	l.made = append(l.made, name)
}

// listening waits until the copy answers on its app port.
func (l *caddyCanaryLab) listening(name string, within time.Duration) error {
	deadline := time.Now().Add(within)
	for {
		out, err := exec.Command("docker", "exec", name, "curl", "-fsS", "-o", "/dev/null", "--max-time", "2", "http://127.0.0.1:8080/").CombinedOutput()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the copy %s never answered on its app port: %w: %s", name, err, out)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// writeAppConfig makes a copy drop a request for /crash unanswered, as a handler that panics does. It is written
// once: writing it again empties it for a moment, and an nginx that reads it then runs and listens on nothing.
func writeAppConfig(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "app.conf")
	config := "server {\n\tlisten 8080;\n\tlocation = /crash { return 444; }\n\tlocation / { root /usr/share/nginx/html; index index.html; }\n}\n"
	if err := os.WriteFile(path, []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// route writes the route provisioning renders for record, served over plain http on the lab's port.
func (l *caddyCanaryLab) route(record *appRecord) {
	l.t.Helper()
	rendered, err := (&Runtime{}).renderRoute(record)
	if err != nil {
		l.t.Fatalf("render: %v", err)
	}
	site := strings.Replace(rendered, caddyCanaryHost+" {\n\ttls {$EXCALIBASE_TLS}\n", "http://"+caddyCanaryHost+":18090 {\n", 1)
	if site == rendered {
		l.t.Fatalf("the rendered route changed shape: %q", rendered)
	}
	caddyfile := "{\n\tauto_https off\n\tadmin off\n}\n" + site
	tmp := filepath.Join(l.dir, "Caddyfile.tmp")
	if err := os.WriteFile(tmp, []byte(caddyfile), 0o644); err != nil {
		l.t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(l.dir, "Caddyfile")); err != nil {
		l.t.Fatal(err)
	}
}

func (l *caddyCanaryLab) startEdge() {
	l.t.Helper()
	name := "excalibase-it-edge-" + shortHash(l.network, 6)
	l.docker("run", "-d", "--name", name, "--network", l.network, "-p", "127.0.0.1::18090", "-v", l.dir+":/etc/caddy:z",
		imagepull.Mirrored(testimages.Caddy211), "caddy", "run", "--config", "/etc/caddy/Caddyfile", "--adapter", "caddyfile", "--watch")
	l.made = append(l.made, name)
	l.base = "http://" + strings.Split(l.docker("port", name, "18090/tcp"), "\n")[0]
}

// isEdgeDrop says the edge closed or reset the connection instead of answering: what its reloads do to a request
// that was being sent as they happened.
func isEdgeDrop(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET)
}

// get answers the Server header's version, or why the request failed.
func (l *caddyCanaryLab) get(client *http.Client) (string, error) {
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, l.base+"/", nil)
	if err != nil {
		return "", err
	}
	request.Host = caddyCanaryHost
	response, err := client.Do(request)
	if isEdgeDrop(err) && l.dropped.Add(1) <= caddyReloadDrops {
		l.t.Logf("the edge closed a connection unanswered; asked again")
		response, err = client.Do(request)
	}
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", errors.New(response.Status)
	}
	server := response.Header.Get("Server")
	for _, version := range []string{caddyCanaryV1, caddyCanaryV2} {
		if strings.HasPrefix(server, version) {
			return version, nil
		}
	}
	return "", errors.New("unknown Server " + server)
}

// tally sends requests on several workers until stop is closed and counts each version and every failure.
type tally struct {
	mu       sync.Mutex
	versions map[string]int
	failures []string
}

func (l *caddyCanaryLab) load(workers int, stop <-chan struct{}) *tally {
	counts := &tally{versions: map[string]int{}}
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
			for {
				select {
				case <-stop:
					return
				default:
				}
				time.Sleep(caddyCanaryPace)
				version, err := l.get(client)
				counts.mu.Lock()
				if err != nil {
					counts.failures = append(counts.failures, err.Error())
				} else {
					counts.versions[version]++
				}
				counts.mu.Unlock()
			}
		}()
	}
	l.t.Cleanup(wg.Wait)
	return counts
}

func (c *tally) snapshot() (map[string]int, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	versions := map[string]int{}
	for k, v := range c.versions {
		versions[k] = v
	}
	return versions, append([]string(nil), c.failures...)
}

// during runs load while step does its work, and answers what the requests saw.
func (l *caddyCanaryLab) during(settle time.Duration, step func()) (map[string]int, []string) {
	stop := make(chan struct{})
	counts := l.load(caddyCanaryWorkers, stop)
	step()
	time.Sleep(settle)
	close(stop)
	time.Sleep(200 * time.Millisecond)
	return counts.snapshot()
}

// EXC-919 on the real edge: a live canary takes about its share, a closed one is drained before its copies go,
// and a canary copy that crashes, or a request that crashes it, fails no other request.
func TestRealCaddyCanaryShareDrainAndCrash(t *testing.T) {
	lab := startCaddyCanaryLab(t)
	serving := []string{lab.app("v1", testimages.NginxUnprivileged127, 0), lab.app("v1", testimages.NginxUnprivileged127, 1), lab.app("v1", testimages.NginxUnprivileged127, 2)}
	canary := lab.app("v2", testimages.NginxUnprivileged128, 0)
	record := &appRecord{Project: "proj-canary", AppID: "app-canary", AppName: "web", Port: 8080, Host: caddyCanaryHost, Serving: serving}
	lab.route(record)
	lab.startEdge()
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	deadline := time.Now().Add(60 * time.Second)
	for version, err := lab.get(client); err != nil || version != caddyCanaryV1; version, err = lab.get(client) {
		if time.Now().After(deadline) {
			t.Fatalf("the edge never served v1: %v", err)
		}
		time.Sleep(300 * time.Millisecond)
	}

	t.Run("a live canary takes about its share", func(t *testing.T) {
		record.Canary = &canaryRecord{Slot: slotGreen, Phase: k8s.CanaryLive, Deploy: "dep-2", Serving: []string{canary}}
		lab.route(record)
		waitForVersion(t, lab, client, caddyCanaryV2)
		versions, failures := lab.during(8*time.Second, func() {})
		total := versions[caddyCanaryV1] + versions[caddyCanaryV2]
		share := float64(versions[caddyCanaryV2]) / float64(total)
		t.Logf("%d requests, %d to the canary (%.0f%%), %d failed", total, versions[caddyCanaryV2], 100*share, len(failures))
		if len(failures) > 0 {
			t.Errorf("failed requests: %v", failures[:min(3, len(failures))])
		}
		if total < 200 || share < 0.15 || share > 0.35 {
			t.Errorf("canary share %.2f of %d requests, want about 0.25", share, total)
		}
	})

	t.Run("a request that crashes its handler takes no copy out", func(t *testing.T) { crashingRequest(t, lab, client) })

	t.Run("a crashed canary copy fails only what it was answering", func(t *testing.T) { crashedCopy(t, lab, canary) })

	t.Run("a closed canary is drained before its copies are removed", func(t *testing.T) {
		second := lab.app("v2b", testimages.NginxUnprivileged128, 0)
		record.Canary = &canaryRecord{Slot: slotGreen, Phase: k8s.CanaryLive, Deploy: "dep-3", Serving: []string{second}}
		lab.route(record)
		waitForVersion(t, lab, client, caddyCanaryV2)
		var after map[string]int
		versions, failures := lab.during(3*time.Second, func() {
			record.Canary = nil
			lab.route(record)
			time.Sleep(DefaultAliasDrain / 10) // the edge reads the route on its own poll; the drain outlasts it, and the retry covers a copy gone early
			lab.docker("rm", "-f", second)
		})
		after, late := lab.during(3*time.Second, func() {})
		failures = append(failures, late...)
		t.Logf("across the close %v; after %v; %d failed in both", versions, after, len(failures))
		if len(failures) > 0 {
			t.Errorf("closing the canary failed %d requests: %v", len(failures), failures[:min(3, len(failures))])
		}
		if after[caddyCanaryV2] > 0 {
			t.Errorf("the closed canary still answered %d requests", after[caddyCanaryV2])
		}
	})
}

func crashingRequest(t *testing.T, lab *caddyCanaryLab, client *http.Client) {
	t.Helper()
	versions, failures := lab.during(3*time.Second, func() {
		for range 5 {
			if status, err := crash(lab, client); err != nil || status != http.StatusBadGateway {
				t.Errorf("a dropped request answered %d (%v), want 502", status, err)
			}
		}
	})
	t.Logf("seen %v, %d failed", versions, len(failures))
	if len(failures) > 0 || versions[caddyCanaryV1] == 0 || versions[caddyCanaryV2] == 0 {
		t.Errorf("after requests that crash: %v, %d failed: %v", versions, len(failures), failures[:min(3, len(failures))])
	}
}

func crashedCopy(t *testing.T, lab *caddyCanaryLab, canary string) {
	t.Helper()
	_, cut := lab.during(time.Second, func() {
		time.Sleep(time.Second)
		lab.docker("kill", canary)
	})
	if len(cut) > caddyCanaryWorkers {
		t.Errorf("the crash cut %d requests, more than were being answered: %v", len(cut), cut[:3])
	}
	versions, failures := lab.during(5*time.Second, func() {})
	t.Logf("%d cut by the crash; then seen %v, %d failed", len(cut), versions, len(failures))
	if len(failures) > 0 {
		t.Errorf("a dead canary failed %d requests: %v", len(failures), failures[:min(3, len(failures))])
	}
}

// crash asks for the page every copy drops unanswered.
func crash(lab *caddyCanaryLab, client *http.Client) (int, error) {
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, lab.base+"/crash", nil)
	if err != nil {
		return 0, err
	}
	request.Host = caddyCanaryHost
	response, err := client.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	return response.StatusCode, nil
}

// A copy that runs and listens on nothing was routed once: the canary's retries hid it until the close took them
// away, and a third of the requests then failed (EXC-1410).
func TestCanaryLabRefusesACopyThatDoesNotListen(t *testing.T) {
	lab := startCaddyCanaryLab(t)
	if err := os.WriteFile(lab.appConfig, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	name := lab.prefix + "silent-0"
	lab.run(name, testimages.NginxUnprivileged127)
	if err := lab.listening(name, 3*time.Second); err == nil {
		t.Fatal("a copy that listens on nothing was taken for one that serves")
	}
}

// Every copy mounts the one config, so writing it again empties it under a copy that is starting.
func TestCanaryLabWritesItsAppConfigOnce(t *testing.T) {
	lab := startCaddyCanaryLab(t)
	before, err := os.Stat(lab.appConfig)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	lab.app("v1", testimages.NginxUnprivileged127, 0)
	after, err := os.Stat(lab.appConfig)
	if err != nil {
		t.Fatal(err)
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Error("the config the copies mount was written again")
	}
}

func waitForVersion(t *testing.T, lab *caddyCanaryLab, client *http.Client, version string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if got, err := lab.get(client); err == nil && got == version {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("the edge never answered %s after the route changed", version)
}
