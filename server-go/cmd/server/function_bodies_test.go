package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/clientaddr"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

const bodiesProject = "proj_bodies0001"

// functionServer serves the real router with one public function on a real socket.
func functionServer(t *testing.T) *httptest.Server {
	t.Helper()
	runtime := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = io.WriteString(w, `{"status":200,"body":"ran"}`)
	}))
	t.Cleanup(runtime.Close)
	return functionServerFor(t, runtime.URL)
}

// functionServerFor is functionServer with the runtime at the given address.
func functionServerFor(t *testing.T, runtimeURL string) *httptest.Server {
	t.Helper()
	return functionServerWithLimit(t, runtimeURL, 10_000, 10_000)
}

// functionServerWithLimit is functionServerFor with the project's own limit of calls.
func functionServerWithLimit(t *testing.T, runtimeURL string, burst int, perSecond float64) *httptest.Server {
	t.Helper()
	instances := fakestore.NewInstances()
	if err := instances.Create(&domain.DatabaseInstance{ProjectID: bodiesProject, OrgID: "org", Status: "ACTIVE"}); err != nil {
		t.Fatal(err)
	}
	functions := edgefn.NewFunctionStore(t.TempDir())
	open := false
	if err := functions.Save(&edgefn.Function{ID: "hook", ProjectID: bodiesProject, Name: "hook", Active: true,
		VerifyJwt: &open, Files: []edgefn.File{{Path: "index.ts", Content: "export default () => new Response('ok')"}}}); err != nil {
		t.Fatal(err)
	}
	platform := &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}
	deps := policyDeps(t, instances, platform, functions)
	deps.fnHandler = handler.NewFunctionHandler(functions, nil, edgefn.NewRuntimeClient(runtimeURL, ""), instances, nil, "")
	deps.fnHandler.SetRateLimit(burst, perSecond)
	router := buildRouter(config.AppConfig{DeploymentMode: "cloud"}, platform, instances, deps)
	edge, err := clientaddr.ParseTrustedProxies("127.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(clientaddr.Middleware(edge)(router))
	t.Cleanup(srv.Close)
	return srv
}

// A call keeps its room until the runtime has its body, not only until it has arrived.
func TestAFunctionCallKeepsItsRoomUntilTheRuntimeHasItsBody(t *testing.T) {
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close() // nothing listens: the calls wait for the runtime to come
	srv := functionServerFor(t, gone.URL)
	wholeCalls(t, srv, 80)
	code, retry := callFunction(t, srv, "/hook", oneAddress, sized(1<<20))
	if code != http.StatusServiceUnavailable || retry == "" {
		t.Errorf("a large call beside 80 whole ones the runtime has not taken: %d, Retry-After %q", code, retry)
	}
}

// A call keeps its room until it ends: what does not fit beside the waiting ones
// is told to try again, small calls get in, and the room is back afterwards.
func TestWholeFunctionCallsThatWaitForTheirFunctionAreBounded(t *testing.T) {
	for name, c := range map[string]struct {
		calls, mostRun int
		from           func(int) string
		another        int // what a large call of another address gets meanwhile
	}{
		"one address":    {80, 62, func(int) string { return oneAddress }, http.StatusOK},
		"many addresses": {150, 124, func(i int) string { return fmt.Sprintf("203.0.%d.1", i%3) }, http.StatusServiceUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			runtime := newWaitingRuntime(t)
			srv := functionServerFor(t, runtime.url)
			results := waitingCalls(srv.URL+"/functions/v1/"+bodiesProject+"/hook", c.calls, c.from)
			refused := runtime.settled(t, c.calls, results)
			if held := c.calls - len(refused); held != c.mostRun {
				t.Errorf("%d calls of 1 MiB are waiting, want %d", held, c.mostRun)
			}
			wantToldToTryAgain(t, refused)
			if code, _ := callFunction(t, srv, "/hook", otherOne, sized(1<<20)); code != c.another {
				t.Errorf("a large call of another address meanwhile: %d, want %d", code, c.another)
			}
			if code, _ := callFunction(t, srv, "/hook", c.from(0), sized(1<<10)); code != http.StatusOK {
				t.Errorf("a small call meanwhile: %d", code)
			}
			runtime.answerAll(t, c.calls-len(refused), results)
			if code, _ := callFunction(t, srv, "/hook", c.from(0), sized(1<<20)); code != http.StatusOK {
				t.Errorf("a large call after they ended: %d", code)
			}
		})
	}
}

// waitingRuntime keeps the calls marked "wait" until it is told to answer.
type waitingRuntime struct {
	url     string
	waiting atomic.Int32
	answer  func()
}

func newWaitingRuntime(t *testing.T) *waitingRuntime {
	t.Helper()
	release := make(chan struct{})
	runtime := &waitingRuntime{answer: sync.OnceFunc(func() { close(release) })}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The address comes before the body. The body of a call that waits is not unpacked:
		// 124 large ones at once take the race detector longer than they may wait.
		head := make([]byte, 4<<10)
		n, _ := io.ReadFull(r.Body, head)
		if bytes.Contains(head[:n], []byte("?wait=1")) {
			if _, err := io.Copy(io.Discard, r.Body); err != nil {
				return
			}
			runtime.waiting.Add(1)
			<-release
			_ = json.NewEncoder(w).Encode(edgefn.InvokeResponse{Status: http.StatusOK})
			return
		}
		var call edgefn.InvokeRequest
		if err := json.NewDecoder(io.MultiReader(bytes.NewReader(head[:n]), r.Body)).Decode(&call); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(edgefn.InvokeResponse{Status: http.StatusOK, Body: strconv.Itoa(len(call.Body))})
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(runtime.answer)
	runtime.url = srv.URL
	return runtime
}

// settled waits until each of n calls is either waiting in the runtime or was
// answered, and returns the answered ones.
func (w *waitingRuntime) settled(t *testing.T, n int, results <-chan refusal) []refusal {
	t.Helper()
	var answered []refusal
	deadline := time.After(30 * time.Second)
	for int(w.waiting.Load())+len(answered) < n {
		select {
		case got := <-results:
			answered = append(answered, got)
		case <-deadline:
			t.Fatalf("of %d calls %d wait and %d were answered", n, w.waiting.Load(), len(answered))
		case <-time.After(20 * time.Millisecond):
		}
	}
	return answered
}

// wantToldToTryAgain checks that each refused call read a whole 503 with Retry-After.
func wantToldToTryAgain(t *testing.T, refused []refusal) {
	t.Helper()
	for _, got := range refused {
		if got.code != http.StatusServiceUnavailable || got.retry == "" || !got.whole {
			t.Fatalf("a call that does not fit: %+v", got)
		}
	}
}

// answerAll lets the n waiting calls go, and each must end well.
func (w *waitingRuntime) answerAll(t *testing.T, n int, results <-chan refusal) {
	t.Helper()
	w.answer()
	for range n {
		if got := <-results; got.code != http.StatusOK {
			t.Errorf("a waiting call, once answered: %+v", got)
		}
	}
}

// refusal is what a call got: status 0 is a cut line, whole says the answer was read to its end.
type refusal struct {
	code  int
	retry string
	whole bool
}

// waitingCall makes one whole call to the function that waits.
func waitingCall(url, from string, body io.Reader) refusal {
	req, err := http.NewRequest(http.MethodPost, url+"?wait=1", body)
	if err != nil {
		return refusal{}
	}
	req.Header.Set("X-Forwarded-For", from)
	client := http.Client{Timeout: time.Minute, Transport: &http.Transport{DisableKeepAlives: true}}
	res, err := client.Do(req)
	if err != nil {
		return refusal{}
	}
	defer res.Body.Close()
	_, err = io.Copy(io.Discard, res.Body)
	return refusal{code: res.StatusCode, retry: res.Header.Get("Retry-After"), whole: err == nil}
}

// waitingCalls starts n calls of 1 MiB at the same moment.
func waitingCalls(url string, n int, from func(int) string) <-chan refusal {
	results := make(chan refusal, n)
	for i := range n {
		go func() { results <- waitingCall(url, from(i), plain(1<<20)) }()
	}
	return results
}

// wholeCalls sends n complete 1 MiB calls from oneAddress and leaves them waiting.
func wholeCalls(t *testing.T, srv *httptest.Server, n int) {
	t.Helper()
	for range n {
		conn, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		go func() {
			_, _ = fmt.Fprintf(conn, "POST /functions/v1/%s/hook HTTP/1.1\r\nHost: x\r\nX-Forwarded-For: %s\r\nContent-Length: %d\r\n\r\n",
				bodiesProject, oneAddress, 1<<20)
			_, _ = conn.Write(make([]byte, 1<<20))
		}()
	}
	time.Sleep(2 * time.Second) // for the server to read them
}

// openCalls starts n calls of the declared size from one address that send one byte and wait.
func openCalls(t *testing.T, srv *httptest.Server, n, size int, from string) {
	t.Helper()
	for range n {
		conn, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		if _, err := fmt.Fprintf(conn, "POST /functions/v1/%s/hook HTTP/1.1\r\nHost: x\r\nX-Forwarded-For: %s\r\nContent-Length: %d\r\n\r\nx",
			bodiesProject, from, size); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(500 * time.Millisecond) // for the server to take them
}

// callFunction makes a whole call and answers the status and Retry-After; status 0 is a cut line.
func callFunction(t *testing.T, srv *httptest.Server, path, from string, body io.Reader) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/functions/v1/"+bodiesProject+path, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Forwarded-For", from)
	client := http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	res, err := client.Do(req)
	if err != nil {
		t.Logf("call: %v", err)
		return 0, ""
	}
	defer res.Body.Close()
	return res.StatusCode, res.Header.Get("Retry-After")
}

func sized(n int) io.Reader { return bytes.NewReader(make([]byte, n)) }

// plain is n bytes of text: as large in the server as sized, but a zero byte is six in JSON, too slow for 150 calls under the race detector.
func plain(n int) io.Reader { return strings.NewReader(strings.Repeat("a", n)) }

const (
	oneAddress = "203.0.113.9"
	otherOne   = "198.51.100.7"
)

func TestUnfinishedFunctionCallsOfOneAddressAreBounded(t *testing.T) {
	srv := functionServer(t)
	openCalls(t, srv, 80, 1<<20, oneAddress)

	for _, path := range []string{"/hook", "/http/hook"} {
		code, retry := callFunction(t, srv, path, oneAddress, sized(1<<20))
		if code != http.StatusServiceUnavailable || retry == "" {
			t.Errorf("%s: a large call beside 80 unfinished ones: %d, Retry-After %q", path, code, retry)
		}
	}
	if code, _ := callFunction(t, srv, "/hook", otherOne, sized(1<<20)); code != http.StatusOK {
		t.Errorf("a large call of another address: %d", code)
	}
	if code, _ := callFunction(t, srv, "/hook", oneAddress, sized(1<<10)); code != http.StatusOK {
		t.Errorf("a small call of the same address: %d", code)
	}
	if code, _ := callFunction(t, srv, "/hook", oneAddress, nil); code != http.StatusOK {
		t.Errorf("a call with no body: %d", code)
	}
}

// A call over the project's own limit of calls a second is told so before its body has
// arrived, and its room is free again: 80 of them do not fill the room for 62.
func TestAnUnfinishedFunctionCallOverTheProjectsLimitIsToldAtOnceAndFreesItsRoom(t *testing.T) {
	srv := functionServerWithLimit(t, "http://127.0.0.1:1", 0, 0)
	for _, path := range []string{"hook", "http/hook"} {
		for i := range 80 {
			conn, err := net.Dial("tcp", srv.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
			_, _ = fmt.Fprintf(conn, "POST /functions/v1/%s/%s HTTP/1.1\r\nHost: x\r\nX-Forwarded-For: %s\r\nContent-Length: %d\r\n\r\nx",
				bodiesProject, path, oneAddress, 1<<20)
			res, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				t.Fatalf("%s, call %d: %v", path, i+1, err)
			}
			_ = res.Body.Close()
			if res.StatusCode != http.StatusTooManyRequests || res.Header.Get("Retry-After") == "" {
				t.Fatalf("%s, call %d: %d, Retry-After %q", path, i+1, res.StatusCode, res.Header.Get("Retry-After"))
			}
		}
	}
}

// A call there is no room for does not spend the project's limit of calls a second:
// 62 have room, 10 more on each route have none, and the limit of 70 still lets another caller in.
func TestFunctionCallsWithNoRoomDoNotSpendTheProjectsLimit(t *testing.T) {
	srv := functionServerWithLimit(t, newWaitingRuntime(t).url, 70, 0)
	openCalls(t, srv, 62, 1<<20, oneAddress)
	for _, path := range []string{"/hook", "/http/hook"} {
		for range 10 {
			if code, _ := callFunction(t, srv, path, oneAddress, sized(1<<20)); code != http.StatusServiceUnavailable {
				t.Fatalf("%s: a large call with no room: %d", path, code)
			}
		}
	}
	if code, _ := callFunction(t, srv, "/hook", otherOne, sized(1<<10)); code != http.StatusOK {
		t.Errorf("another caller beside 20 calls with no room: %d", code)
	}
}

func TestSmallFunctionCallsGetInWhenLargeBodiesFillTheirRoom(t *testing.T) {
	srv := functionServer(t)
	for _, from := range []string{"203.0.113.1", "203.0.113.2", "203.0.113.3"} {
		openCalls(t, srv, 70, 1<<20, from)
	}
	if code, _ := callFunction(t, srv, "/hook", otherOne, sized(1<<20)); code != http.StatusServiceUnavailable {
		t.Errorf("a large call while unfinished bodies fill the room: %d", code)
	}
	if code, _ := callFunction(t, srv, "/hook", otherOne, sized(1<<10)); code != http.StatusOK {
		t.Errorf("a small call meanwhile: %d", code)
	}
}

func TestAFunctionCallerThatLeavesFreesItsRoom(t *testing.T) {
	srv := functionServer(t)
	var conns []net.Conn
	for range 80 {
		conn, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, conn)
		_, _ = fmt.Fprintf(conn, "POST /functions/v1/%s/hook HTTP/1.1\r\nHost: x\r\nX-Forwarded-For: %s\r\nContent-Length: %d\r\n\r\nx",
			bodiesProject, oneAddress, 1<<20)
	}
	time.Sleep(500 * time.Millisecond)
	for _, conn := range conns {
		_ = conn.Close()
	}
	time.Sleep(500 * time.Millisecond)
	if code, _ := callFunction(t, srv, "/hook", oneAddress, sized(1<<20)); code != http.StatusOK {
		t.Errorf("after they left: %d", code)
	}
}

// A call of no declared length counts as the largest one.
func TestAFunctionCallWithNoLengthIsBoundedToo(t *testing.T) {
	srv := functionServer(t)
	openCalls(t, srv, 80, 1<<20, oneAddress)
	code, _ := callFunction(t, srv, "/hook", oneAddress, io.MultiReader(strings.NewReader("x")))
	if code != http.StatusServiceUnavailable {
		t.Errorf("a chunked call beside 80 unfinished ones: %d", code)
	}
}

// What a customer does is not refused as busy. The project's own limit of calls a
// second is lifted here, so that only the room for bodies is measured.
func TestACustomersParallelAndSlowFunctionCallsAllGetIn(t *testing.T) {
	srv := functionServer(t)
	allGetIn(t, srv, 200, 1<<10, 0)
	allGetIn(t, srv, 50, 1<<20, 100*time.Millisecond) // still arriving together
}

// allGetIn makes n calls at once from one address and wants every one run.
func allGetIn(t *testing.T, srv *httptest.Server, n, size int, pause time.Duration) {
	t.Helper()
	codes := make(chan int, n)
	for range n {
		go func() { codes <- pacedCall(srv, size, pause) }()
	}
	got := map[int]int{}
	for range n {
		got[<-codes]++
	}
	if got[http.StatusOK] != n {
		t.Errorf("%d calls of %d bytes: %v", n, size, got)
	}
}

// pacedCall is the status of one whole call, 0 for a cut line.
func pacedCall(srv *httptest.Server, size int, pause time.Duration) int {
	body := sized(size)
	if pause > 0 {
		body = &latePieces{left: size, pause: pause}
	}
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/functions/v1/"+bodiesProject+"/hook", body)
	if err != nil {
		return 0
	}
	req.ContentLength = int64(size)
	req.Header.Set("X-Forwarded-For", otherOne)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, res.Body)
	return res.StatusCode
}

// latePieces gives a body in eight pieces with a pause before each.
type latePieces struct {
	left  int
	pause time.Duration
}

func (p *latePieces) Read(buf []byte) (int, error) {
	if p.left == 0 {
		return 0, io.EOF
	}
	time.Sleep(p.pause)
	n := min(p.left, len(buf), 128<<10)
	p.left -= n
	return n, nil
}
