package engineproxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeEngine answers inspects from a fixed table and records every request
// that reached it, so a test can tell a refused call from a forwarded one.
type fakeEngine struct {
	mu            sync.Mutex
	forwarded     []string
	queries       map[string]string            // "METHOD path" -> raw query of the last such request
	containers    map[string]map[string]string // name or id -> labels
	volumes       map[string]map[string]string // volume name -> labels
	netLabels     map[string]map[string]string // network name -> labels; a name not listed has no such network
	brokenNets    map[string]bool              // networks whose inspect the engine fails
	execs         map[string]string            // exec id -> container
	networks      map[string][]string          // container -> the networks it is on
	images        map[string]string            // container -> its image
	mounts        map[string][]string          // container -> the named volumes it mounts
	brokenVolumes map[string]bool              // volumes whose inspect the engine fails
	// failVolumeCreate and failVolumeDelete make the engine answer a volume create or delete with 500.
	failVolumeCreate, failVolumeDelete bool
	// securityOptions are what /info lists.
	securityOptions []string
	// runtimes are the OCI runtimes /info lists, by name, with the binary each runs; failInfo makes /info fail.
	runtimes map[string]string
	failInfo bool
	running  map[string]bool // containers the engine reports running
	// driverStatus is what /info lists as the storage driver's status; loadReply answers an image load,
	// and loads holds each archive the engine read whole, loadCut each one whose stream broke.
	driverStatus [][2]string
	loadReply    string
	loads        [][]byte
	loadCut      int
}

// inspectBody is what the engine answers to a container inspect.
func (f *fakeEngine) inspectBody(ref string, labels map[string]string) map[string]any {
	attached := map[string]any{}
	for _, name := range f.networks[ref] {
		attached[name] = map[string]any{}
	}
	mounted := []any{}
	for _, name := range f.mounts[ref] {
		mounted = append(mounted, map[string]any{"Type": "volume", "Name": name})
	}
	return map[string]any{"Id": ref, "Name": "/" + ref, "State": map[string]any{"Running": f.running[ref]}, "Config": map[string]any{"Labels": labels, "Image": f.images[ref]},
		"Mounts":          mounted,
		"NetworkSettings": map[string]any{"Networks": attached}}
}

// serveVolume answers a volume inspect, or deletes the volume.
func (f *fakeEngine) serveVolume(w http.ResponseWriter, r *http.Request, name string) {
	if r.Method == http.MethodDelete {
		f.mu.Lock()
		if f.failVolumeDelete {
			f.mu.Unlock()
			http.Error(w, `{"message":"volume in use"}`, http.StatusConflict)
			return
		}
		delete(f.volumes, name)
		f.mu.Unlock()
		w.WriteHeader(http.StatusOK)
		return
	}
	if f.brokenVolumes[name] {
		http.Error(w, `{"message":"engine unavailable"}`, http.StatusInternalServerError)
		return
	}
	labels, ok := f.volumes[name]
	if !ok {
		http.Error(w, `{"message":"no such volume"}`, http.StatusNotFound)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"Name": name, "Labels": labels})
}

// serveNetwork answers a network inspect from netLabels.
func (f *fakeEngine) serveNetwork(w http.ResponseWriter, name string) {
	if f.brokenNets[name] {
		http.Error(w, `{"message":"engine unavailable"}`, http.StatusInternalServerError)
		return
	}
	labels, ok := f.netLabels[name]
	if !ok {
		http.Error(w, `{"message":"no such network"}`, http.StatusNotFound)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"Name": name, "Labels": labels})
}

func (f *fakeEngine) serveContainer(w http.ResponseWriter, ref string) {
	labels, ok := f.containers[ref]
	if !ok {
		http.Error(w, `{"message":"No such container"}`, http.StatusNotFound)
		return
	}
	_ = json.NewEncoder(w).Encode(f.inspectBody(ref, labels))
}

func (f *fakeEngine) serveExec(w http.ResponseWriter, id string) {
	owner, ok := f.execs[id]
	if !ok {
		http.Error(w, `{"message":"No such exec instance"}`, http.StatusNotFound)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"ID": id, "ContainerID": owner})
}

func (f *fakeEngine) serveInfo(w http.ResponseWriter) {
	if f.failInfo {
		http.Error(w, `{"message":"no info"}`, http.StatusInternalServerError)
		return
	}
	runtimes := map[string]any{}
	for name, binary := range f.runtimes {
		runtimes[name] = map[string]any{"path": binary}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"SecurityOptions": f.securityOptions, "Runtimes": runtimes, "DriverStatus": f.driverStatus})
}

func (f *fakeEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.forwarded = append(f.forwarded, r.Method+" "+r.URL.Path)
	if f.queries == nil {
		f.queries = map[string]string{}
	}
	f.queries[r.Method+" "+r.URL.Path] = r.URL.RawQuery
	f.mu.Unlock()
	path := stripVersion(r.URL.Path)
	switch {
	case r.Method == http.MethodGet && path == "/info":
		f.serveInfo(w)
	case r.Method == http.MethodGet && path == "/containers/json":
		_, _ = w.Write([]byte("[]"))
	case r.Method == http.MethodPost && path == "/images/load":
		f.serveLoad(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/json"):
		f.serveContainer(w, strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/json"))
	case r.Method == http.MethodPost && path == "/volumes/create" && f.failVolumeCreate:
		http.Error(w, `{"message":"cannot create"}`, http.StatusInternalServerError)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/networks/") && f.netLabels != nil:
		f.serveNetwork(w, strings.TrimPrefix(path, "/networks/"))
	case strings.HasPrefix(path, "/volumes/") && (r.Method == http.MethodGet || r.Method == http.MethodDelete):
		f.serveVolume(w, r, strings.TrimPrefix(path, "/volumes/"))
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/exec/") && strings.HasSuffix(path, "/json"):
		f.serveExec(w, strings.TrimSuffix(strings.TrimPrefix(path, "/exec/"), "/json"))
	case r.Header.Get("Upgrade") != "" && strings.Contains(path, "exec-gone"):
		http.Error(w, `{"message":"no such exec"}`, http.StatusNotFound)
	case r.Header.Get("Upgrade") != "" && strings.HasPrefix(path, "/exec/"):
		// Podman 4.9 answers an attached exec start with 200 and then the
		// raw stream on the same connection, not 101.
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/vnd.docker.raw-stream\r\n\r\nexec output")
		_ = buf.Flush()
	default:
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Echo-Body", string(body))
		w.WriteHeader(http.StatusOK)
	}
}

func (f *fakeEngine) reached(call string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.forwarded {
		if c == call {
			return true
		}
	}
	return false
}

func newProxy(t *testing.T) (*fakeEngine, *httptest.Server) {
	t.Helper()
	return newProxyWith(t, testPolicy())
}

func newProxyWith(t *testing.T, policy Policy) (*fakeEngine, *httptest.Server) {
	t.Helper()
	engine, handler := newHandlerWith(t, policy)
	proxy := httptest.NewServer(handler)
	t.Cleanup(proxy.Close)
	return engine, proxy
}

func newHandlerWith(t *testing.T, policy Policy) (*fakeEngine, *Handler) {
	t.Helper()
	engine := &fakeEngine{
		containers: map[string]map[string]string{
			"excalibase-p1-postgres":  {"excalibase.managed": "true"},
			"excalibase-provisioning": {"com.docker.compose.service": "provisioning"},
		},
		execs: map[string]string{"exec-managed": "excalibase-p1-postgres", "exec-platform": "excalibase-provisioning",
			"exec-gone": "excalibase-p1-postgres"},
	}
	upstream := httptest.NewServer(engine)
	t.Cleanup(upstream.Close)
	target, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(policy, target, http.DefaultTransport).WithUpgradeDial(
		func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", target.Host)
		})
	return engine, handler
}

func call(t *testing.T, base, method, path, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, base+path, bytes.NewBufferString(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func TestHandlerForwardsTheCallsTheProvisionerMakes(t *testing.T) {
	engine, proxy := newProxy(t)
	allowed := []struct{ method, path string }{
		{http.MethodGet, "/_ping"},
		{http.MethodHead, "/_ping"},
		{http.MethodGet, "/v1.47/version"},
		{http.MethodGet, "/v1.47/images/json"},
		{http.MethodGet, "/v1.47/images/ghcr.io/acme/web:1.2/json"},
		{http.MethodPost, "/v1.47/images/create?fromImage=postgres&tag=17"},
		{http.MethodGet, "/v1.47/containers/excalibase-p1-postgres/json"},
		{http.MethodPost, "/v1.47/containers/excalibase-p1-postgres/start"},
		{http.MethodPost, "/v1.47/containers/excalibase-p1-postgres/stop?t=30"},
		{http.MethodDelete, "/v1.47/containers/excalibase-p1-postgres?force=1&v=1"},
		{http.MethodPut, "/v1.47/containers/excalibase-p1-postgres/archive?path=/var/lib/postgresql/data"},
		{http.MethodGet, "/v1.47/containers/excalibase-p1-postgres/archive?path=/walarchive"},
		{http.MethodPost, "/v1.47/exec/exec-managed/start"},
		{http.MethodGet, "/v1.47/exec/exec-managed/json"},
	}
	for _, tc := range allowed {
		body := "{}"
		if strings.Contains(tc.path, "/images/create") {
			body = "" // the engine client sends a pull with no body
		}
		resp := call(t, proxy.URL, tc.method, tc.path, body)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s %s = %d, want forwarded", tc.method, tc.path, resp.StatusCode)
		}
	}
	if !engine.reached("POST /v1.47/containers/excalibase-p1-postgres/start") {
		t.Fatal("start never reached the engine")
	}
}

func TestHandlerRefusesEverythingElse(t *testing.T) {
	engine, proxy := newProxy(t)
	refused := []struct{ method, path string }{
		{http.MethodGet, "/v1.47/containers/json"},
		{http.MethodDelete, "/v1.47/images/ghcr.io/acme/web:1.2"},
		{http.MethodPost, "/v1.47/images/ghcr.io/acme/web:1.2/json"},
		{http.MethodGet, "/v1.47/images//json"},
		{http.MethodPost, "/v1.47/containers/excalibase-provisioning/stop"},
		{http.MethodDelete, "/v1.47/containers/excalibase-provisioning"},
		{http.MethodGet, "/v1.47/containers/excalibase-provisioning/archive?path=/var/lib/excalibase"},
		{http.MethodPost, "/v1.47/containers/excalibase-provisioning/exec"},
		{http.MethodPost, "/v1.47/exec/exec-platform/start"},
		{http.MethodGet, "/v1.47/containers/unknown/json"},
		{http.MethodPost, "/v1.47/containers/excalibase-p1-postgres/update"},
		{http.MethodPost, "/v1.47/volumes/create"},
		{http.MethodPost, "/v1.47/networks/create"},
		{http.MethodPost, "/v1.47/build"},
		{http.MethodDelete, "/v1.47/images/postgres:17"},
		{http.MethodPost, "/v1.47/swarm/init"},
		{http.MethodPost, "/v1.47/containers/../../swarm/init"},
		{http.MethodPost, "/v1.47/containers/excalibase-p1-postgres%2Fstart"},
	}
	for _, tc := range refused {
		resp := call(t, proxy.URL, tc.method, tc.path, "{}")
		if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s %s = %d, want refused", tc.method, tc.path, resp.StatusCode)
		}
		forwardedPath, _, _ := strings.Cut(tc.path, "?")
		if engine.reached(tc.method + " " + forwardedPath) {
			t.Errorf("%s %s reached the engine", tc.method, tc.path)
		}
	}
	for _, mutating := range []string{"POST /v1.47/containers/excalibase-provisioning/stop", "DELETE /v1.47/containers/excalibase-provisioning", "POST /v1.47/exec/exec-platform/start"} {
		if engine.reached(mutating) {
			t.Errorf("%s reached the engine", mutating)
		}
	}
}

func TestHandlerChecksTheCreateBodyAndForwardsItUnchanged(t *testing.T) {
	engine, proxy := newProxy(t)
	body := string(createBody(t, nil))
	resp := call(t, proxy.URL, http.MethodPost, "/v1.47/containers/create?name=excalibase-p1-postgres", body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create = %d", resp.StatusCode)
	}
	if got := resp.Header.Get("X-Echo-Body"); got != body {
		t.Fatalf("engine got a different body:\n%s", got)
	}

	bad := string(createBody(t, func(b map[string]any) { hostConfig(b)["Privileged"] = true }))
	resp = call(t, proxy.URL, http.MethodPost, "/v1.47/containers/create?name=excalibase-p2-postgres", bad)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("privileged create = %d, want 403", resp.StatusCode)
	}
	var refusal struct{ Message string }
	if err := json.NewDecoder(resp.Body).Decode(&refusal); err != nil || !strings.Contains(refusal.Message, "Privileged") {
		t.Fatalf("refusal %q does not say why (%v)", refusal.Message, err)
	}
	if creates := strings.Count(strings.Join(engine.forwarded, ","), "containers/create"); creates != 1 {
		t.Fatalf("engine saw %d creates, want only the allowed one", creates)
	}
}

func TestHandlerChecksExecCreateOnManagedContainersOnly(t *testing.T) {
	_, proxy := newProxy(t)
	if resp := call(t, proxy.URL, http.MethodPost, "/v1.47/containers/excalibase-p1-postgres/exec", `{"Cmd":["pg_isready"]}`); resp.StatusCode != http.StatusOK {
		t.Fatalf("exec create on a tenant = %d", resp.StatusCode)
	}
	if resp := call(t, proxy.URL, http.MethodPost, "/v1.47/containers/excalibase-p1-postgres/exec", `{"Cmd":["sh"],"Privileged":true}`); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("privileged exec = %d, want 403", resp.StatusCode)
	}
}

// A second name could be the one another engine reads.
func TestHandlerRefusesACreateNamedTwice(t *testing.T) {
	_, proxy := newProxy(t)
	resp := call(t, proxy.URL, http.MethodPost, "/v1.47/containers/create?name=excalibase-p1-x&name=provisioning", string(createBody(t, nil)))
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("create named twice = %d, want 403", resp.StatusCode)
	}
}

// upgrade sends an attached exec start the way the Docker client does and
// returns everything the proxy sends back.
func upgrade(t *testing.T, proxy, path string) string {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(proxy, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	body := `{"Detach":false,"Tty":false}`
	_, _ = conn.Write([]byte("POST " + path + " HTTP/1.1\r\nHost: engine\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n" +
		"Content-Type: application/json\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n" + body))
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	out, _ := io.ReadAll(bufio.NewReader(conn))
	return string(out)
}

func TestHandlerSplicesAnAttachedExecOfAManagedContainer(t *testing.T) {
	_, proxy := newProxy(t)
	got := upgrade(t, proxy.URL, "/v1.41/exec/exec-managed/start")
	if !strings.HasPrefix(got, "HTTP/1.1 200 OK") || !strings.HasSuffix(got, "exec output") {
		t.Fatalf("attached exec not relayed: %q", got)
	}
}

func TestHandlerRefusesAnAttachedExecOfAPlatformContainer(t *testing.T) {
	engine, proxy := newProxy(t)
	got := upgrade(t, proxy.URL, "/v1.41/exec/exec-platform/start")
	if !strings.HasPrefix(got, "HTTP/1.1 403") || engine.reached("POST /v1.41/exec/exec-platform/start") {
		t.Fatalf("attached exec of a platform container: %q", got)
	}
}

// A refused upgrade leaves the engine connection speaking HTTP: a second
// request pipelined behind it must never reach the engine unchecked.
func TestHandlerNeverSplicesAnUnhijackedAnswer(t *testing.T) {
	engine, proxy := newProxy(t)
	conn, err := net.Dial("tcp", strings.TrimPrefix(proxy.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = conn.Write([]byte("POST /v1.41/exec/exec-gone/start HTTP/1.1\r\nHost: engine\r\nConnection: Upgrade\r\nUpgrade: tcp\r\nContent-Length: 2\r\n\r\n{}" +
		"POST /v1.41/containers/excalibase-provisioning/stop HTTP/1.1\r\nHost: engine\r\nContent-Length: 0\r\n\r\n"))
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.ReadAll(conn)
	if engine.reached("POST /v1.41/containers/excalibase-provisioning/stop") {
		t.Fatal("a pipelined request reached the engine unchecked")
	}
}

func TestHandlerSplicesOnlyExecStart(t *testing.T) {
	engine, proxy := newProxy(t)
	got := upgrade(t, proxy.URL, "/v1.41/containers/excalibase-p1-postgres/start")
	if strings.HasSuffix(got, "exec output") || !engine.reached("POST /v1.41/containers/excalibase-p1-postgres/start") {
		t.Fatalf("a container start with an Upgrade header was spliced: %q", got)
	}
}

const imagesCreate = "POST /v1.47/images/create"

func postImagePull(t *testing.T, base, query string, body io.Reader, contentType string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, base+"/v1.47/images/create?"+query, body)
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// The engine reads form-encoded body values over the query, so a pull may carry no body at all.
func TestImagePullRefusesAFormBodyThatOverridesTheQuery(t *testing.T) {
	engine, proxy := newProxy(t)
	form := "fromImage=&fromSrc=http://169.254.169.254/x.tar&repo=postgres&tag=17"
	resp := postImagePull(t, proxy.URL, "fromImage=postgres&tag=17", strings.NewReader(form), "application/x-www-form-urlencoded")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("pull with a form body = %d, want refused", resp.StatusCode)
	}
	if engine.reached(imagesCreate) {
		t.Fatal("the pull reached the engine")
	}
}

func TestImagePullRefusesAChunkedBody(t *testing.T) {
	engine, proxy := newProxy(t)
	body := io.NopCloser(strings.NewReader("fromSrc=http://169.254.169.254/x.tar"))
	resp := postImagePull(t, proxy.URL, "fromImage=postgres&tag=17", body, "application/x-www-form-urlencoded")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("pull with a chunked body = %d, want refused", resp.StatusCode)
	}
	if engine.reached(imagesCreate) {
		t.Fatal("the pull reached the engine")
	}
}

func TestImagePullForwardsOnlyTheNamedQueryKeys(t *testing.T) {
	engine, proxy := newProxy(t)
	resp := postImagePull(t, proxy.URL, "fromImage=postgres&tag=17&platform=linux/amd64&fromSrc=http://169.254.169.254/x.tar&repo=other&changes=ENV+X%3D1&message=m", nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pull = %d, want forwarded", resp.StatusCode)
	}
	want := "fromImage=postgres&platform=linux%2Famd64&tag=17"
	engine.mu.Lock()
	got := engine.queries[imagesCreate]
	engine.mu.Unlock()
	if got != want {
		t.Fatalf("engine got query %q, want %q", got, want)
	}
}

// A body check allocates a few dozen times the body, so only a few run at once.
func TestBodyChecksBeyondTheLimitAreRefusedWithUnavailable(t *testing.T) {
	engine, handler := newHandlerWith(t, testPolicy())
	handler.bodyCheckWait = 10 * time.Millisecond
	for range cap(handler.bodyChecks) {
		handler.bodyChecks <- struct{}{}
	}
	body := string(createBody(t, nil))
	req := httptest.NewRequest(http.MethodPost, "/v1.47/containers/create?name=excalibase-p1-postgres", strings.NewReader(body))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("create with every body check taken = %d, want 503", recorder.Code)
	}
	if engine.reached("POST /v1.47/containers/create") {
		t.Fatal("the create reached the engine")
	}
	<-handler.bodyChecks
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1.47/containers/create?name=excalibase-p1-postgres", strings.NewReader(body)))
	if recorder.Code == http.StatusServiceUnavailable {
		t.Fatal("a free body check slot still answered 503")
	}
}

func TestImagePullRefusesWhatIsNotOneNamedImage(t *testing.T) {
	for _, query := range []string{
		"fromSrc=http://169.254.169.254/x.tar&repo=evil",
		"fromSrc=-&repo=evil",
		"",
		"tag=17",
		"fromImage=",
		"fromImage=postgres&fromImage=excalibase/provisioning",
	} {
		engine, proxy := newProxy(t)
		resp := postImagePull(t, proxy.URL, query, nil, "")
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("pull ?%s = %d, want refused", query, resp.StatusCode)
		}
		if engine.reached(imagesCreate) {
			t.Errorf("pull ?%s reached the engine", query)
		}
	}
}

// A request that finds every slot taken waits for one rather than being turned away to
// reconnect, which is what keeps a flood from piling up half-closed connections.
func TestABodyCheckWaitsForASlotThatFreesInTime(t *testing.T) {
	engine, handler := newHandlerWith(t, testPolicy())
	handler.bodyCheckWait = 5 * time.Second
	for range cap(handler.bodyChecks) {
		handler.bodyChecks <- struct{}{}
	}
	time.AfterFunc(50*time.Millisecond, func() { <-handler.bodyChecks })
	body := string(createBody(t, nil))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1.47/containers/create?name=excalibase-p1-postgres", strings.NewReader(body)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("create that waited for a slot = %d, want forwarded", recorder.Code)
	}
	if !engine.reached("POST /v1.47/containers/create") {
		t.Fatal("the create never reached the engine")
	}
}

func TestABodyCheckStopsWaitingWhenTheClientGoesAway(t *testing.T) {
	engine, handler := newHandlerWith(t, testPolicy())
	handler.bodyCheckWait = time.Minute
	for range cap(handler.bodyChecks) {
		handler.bodyChecks <- struct{}{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	request := httptest.NewRequest(http.MethodPost, "/v1.47/containers/create?name=excalibase-p1-postgres", strings.NewReader(string(createBody(t, nil)))).WithContext(ctx)
	done := make(chan int, 1)
	go func() {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		done <- recorder.Code
	}()
	select {
	case code := <-done:
		if code == http.StatusOK {
			t.Fatalf("a cancelled request was answered %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the request kept waiting after its client went away")
	}
	if engine.reached("POST /v1.47/containers/create") {
		t.Fatal("a cancelled create reached the engine")
	}
}
