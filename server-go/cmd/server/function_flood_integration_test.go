//go:build integration

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

const (
	floodRuntimeURL = "FLOOD_RUNTIME_URL"
	floodProject    = "proj_flood00001"
	floodFunction   = "hook"
	floodCallPath   = "/functions/v1/" + floodProject + "/" + floodFunction
	burstProject    = "proj_flood00002" // a burst spends its own project's limit of calls a second
	burstCallPath   = "/functions/v1/" + burstProject + "/" + floodFunction
	floodCaller     = "198.51.100.200"
	floodSeconds    = 180
	floodPerSecond  = 50
)

// serveFloodFunction gives the flood's server one public function in each project,
// run by the runtime the test stands in for.
func serveFloodFunction(t *testing.T, deps *handlerDeps, instances *fakestore.Instances, functions *edgefn.FunctionStore) {
	t.Helper()
	runtime := os.Getenv(floodRuntimeURL)
	if runtime == "" {
		return
	}
	open := false
	for _, project := range []string{floodProject, burstProject} {
		if err := instances.Create(&domain.DatabaseInstance{ProjectID: project, OrgID: "org-flood", Status: "ACTIVE"}); err != nil {
			t.Fatal(err)
		}
		if err := functions.Save(&edgefn.Function{ID: floodFunction, ProjectID: project, Name: floodFunction, Active: true,
			VerifyJwt: &open, Files: []edgefn.File{{Path: "index.ts", Content: "export default () => new Response('ok')"}}}); err != nil {
			t.Fatal(err)
		}
	}
	deps.fnHandler = handler.NewFunctionHandler(functions, nil, edgefn.NewRuntimeClient(runtime, ""), instances, nil, "")
	deps.fnHandler.SetRateLimit(functionCallsPerSecond, functionCallsPerSecond) // as one replica does
}

// standInRuntime answers each call with the length of the body it was given.
func standInRuntime(t *testing.T) string {
	t.Helper()
	runtime := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var call edgefn.InvokeRequest
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(edgefn.InvokeResponse{Status: http.StatusOK, Body: strconv.Itoa(len(call.Body))})
	}))
	t.Cleanup(runtime.Close)
	return runtime.URL
}

// answers counts what calls got: a status, or 0 for a line cut without one.
type answers struct {
	mu  sync.Mutex
	got map[int]int
}

func (a *answers) add(code int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.got == nil {
		a.got = map[int]int{}
	}
	a.got[code]++
}

// pacedBody hands out a body at a phone's speed.
type pacedBody struct {
	rest   []byte
	second int
}

func (p *pacedBody) Read(buf []byte) (int, error) {
	if len(p.rest) == 0 {
		return 0, io.EOF
	}
	n := copy(buf, p.rest[:min(len(p.rest), p.second/10)])
	p.rest = p.rest[n:]
	time.Sleep(time.Second * time.Duration(n) / time.Duration(p.second))
	return n, nil
}

const phoneBytesASecond = 1_000_000 / 8

// call makes one whole call and checks the function got all of it.
func call(addr, path, from string, size, bytesASecond int, into *answers) {
	var body io.Reader = bytes.NewReader(make([]byte, size))
	if bytesASecond > 0 {
		body = &pacedBody{rest: make([]byte, size), second: bytesASecond}
	}
	req, err := http.NewRequest(http.MethodPost, "http://"+addr+path, body)
	if err != nil {
		into.add(0)
		return
	}
	req.ContentLength = int64(size)
	req.Header.Set("X-Forwarded-For", from)
	client := http.Client{Timeout: time.Minute, Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := client.Do(req)
	if err != nil {
		into.add(0)
		return
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil || (resp.StatusCode == http.StatusOK && string(got) != strconv.Itoa(size)) {
		into.add(0)
		return
	}
	into.add(resp.StatusCode)
}

func calls(addr, from string, n, size, bytesASecond int) map[int]int {
	return callsOf(floodCallPath, addr, from, n, size, bytesASecond)
}

func callsOf(path, addr, from string, n, size, bytesASecond int) map[int]int {
	var got answers
	var group sync.WaitGroup
	for range n {
		group.Add(1)
		go func() { defer group.Done(); call(addr, path, from, size, bytesASecond, &got) }()
	}
	group.Wait()
	return got.got
}

// unfinishedCall sends all of a 1 MiB body but its last byte and reads what comes back.
func unfinishedCall(addr, from string, payload []byte, until time.Time, refused *answers) {
	conn, err := net.DialTimeout("tcp", addr, 10*time.Second)
	if err != nil {
		return
	}
	defer conn.Close()
	_ = conn.SetDeadline(until)
	_, _ = io.WriteString(conn, "POST "+floodCallPath+" HTTP/1.1\r\nHost: flood\r\nContent-Length: "+
		strconv.Itoa(len(payload)+1)+"\r\nX-Forwarded-For: "+from+"\r\n\r\n")
	_, _ = conn.Write(payload)
	answer := make([]byte, 12)
	if _, err := io.ReadFull(conn, answer); err == nil {
		code, _ := strconv.Atoi(string(answer[9:]))
		refused.add(code)
	}
}

// floodFunctions starts floodPerSecond unfinished calls each second, until the
// server is gone at the latest.
func floodFunctions(t *testing.T, server floodServer, seconds, size int, from func(int) string) *answers {
	t.Helper()
	payload := make([]byte, size-1)
	refused := &answers{}
	until := time.Now().Add(time.Duration(seconds)*time.Second + 10*time.Second)
	var group sync.WaitGroup
	defer group.Wait()
	for second := 1; second <= seconds; second++ {
		for i := range floodPerSecond {
			group.Add(1)
			go func() {
				defer group.Done()
				unfinishedCall(server.addr, from(second*floodPerSecond+i), payload, until, refused)
			}()
		}
		time.Sleep(time.Second)
		if running, state := server.alive(t); !running {
			t.Errorf("the server stopped after %d seconds of unfinished calls: %s", second, state)
			return refused
		}
	}
	return refused
}

func TestAFloodOfFunctionBodiesLeavesThePlatformServing(t *testing.T) {
	dsn, _ := floodDatabase(t)
	server := startFloodServer(t, dsn, standInRuntime(t))
	if got := calls(server.addr, floodCaller, 1, 1<<10, 0); got[http.StatusOK] != 1 {
		t.Fatalf("a call before the flood: %v\n%s", got, server.logs(t))
	}

	var steady answers
	var made atomic.Int32
	stop := make(chan struct{})
	var customer sync.WaitGroup
	customer.Add(2)
	go func() { defer customer.Done(); callAllDay(server.addr, stop, &made, &steady) }()
	go func() { defer customer.Done(); callInRounds(t, server.addr) }()

	refused := floodFunctions(t, server, floodSeconds, 1<<20, func(int) string { return floodAttacker })
	close(stop)
	customer.Wait()

	running, state := server.alive(t)
	t.Logf("server %s; flood answers %v; the steady caller made %d calls: %v", state, refused.got, made.Load(), steady.got)
	if !running {
		t.Fatalf("the flood stopped the server: %s\n%s", state, server.logs(t))
	}
	t.Logf("most memory held: %s bytes of %d", server.peak(t), floodMemory)
	// The flood and the steady caller share a project. The flood never spends its limit of
	// calls a second: only a call with room for its body counts, about 60 a minute.
	if steady.got[http.StatusOK] != int(made.Load()) {
		t.Errorf("the steady caller: %v of %d", steady.got, made.Load())
	}
	for code := range refused.got {
		if code != http.StatusServiceUnavailable {
			t.Errorf("unfinished calls were answered %v, want only 503", refused.got)
		}
	}
	time.Sleep(2 * time.Second)
	if got := calls(server.addr, floodAttacker, 1, 1<<20, 0); got[http.StatusOK] != 1 {
		t.Errorf("a 1 MiB call from the flooding address afterwards: %v", got)
	}
}

// From many addresses a large call may be refused while the flood lasts; the server
// lives, and small calls still have their own room while large bodies hold theirs.
func TestAFloodOfFunctionBodiesFromManyAddressesLeavesThePlatformUp(t *testing.T) {
	dsn, _ := floodDatabase(t)
	runtime := standInRuntime(t)
	many := func(i int) string { return fmt.Sprintf("203.0.%d.%d", i/250, i%250+1) }
	for name, size := range map[string]int{"large bodies": 1 << 20, "small bodies": 64 << 10} {
		t.Run(name, func(t *testing.T) {
			server := startFloodServer(t, dsn, runtime)
			flooding := make(chan struct{})
			var meanwhile map[int]int
			go func() {
				defer close(flooding)
				time.Sleep(20 * time.Second)
				meanwhile = calls(server.addr, floodCaller, 20, 1<<10, 0)
			}()
			floodFunctions(t, server, 90, size, many)
			<-flooding
			running, state := server.alive(t)
			t.Logf("%s from many addresses: server %s, most memory %s, 20 small calls meanwhile %v", name, state, server.peak(t), meanwhile)
			if !running {
				t.Fatalf("the flood stopped the server: %s", state)
			}
			if name == "large bodies" && meanwhile[http.StatusOK] != 20 {
				t.Errorf("small calls while large bodies fill their room: %v", meanwhile)
			}
			time.Sleep(2 * time.Second)
			if got := calls(server.addr, floodCaller, 1, 1<<20, 0); got[http.StatusOK] != 1 {
				t.Errorf("a 1 MiB call afterwards: %v", got)
			}
		})
	}
}

// Whole calls to a function that does not answer yet are all held by the server:
// only as many run as there is room for, and the room is back when they end.
func TestAFloodOfWholeFunctionCallsThatWaitLeavesThePlatformUp(t *testing.T) {
	dsn, _ := floodDatabase(t)
	one := func(int) string { return floodAttacker }
	many := func(i int) string { return fmt.Sprintf("203.0.%d.%d", i%5, i%250+1) }
	for name, c := range map[string]struct {
		calls, size, mostRun int
		from                 func(int) string
		smallGetIn           bool
	}{
		"large from one address":    {600, 1 << 20, 62, one, true},
		"large from many addresses": {600, 1 << 20, 124, many, true},
		"small from many addresses": {2000, 64 << 10, 1706, many, false},
	} {
		t.Run(name, func(t *testing.T) {
			runtime := newWaitingRuntime(t)
			server := startFloodServer(t, dsn, runtime.url)
			results := make(chan refusal, c.calls)
			sendWaitingCalls(t, server, c.calls, func(i int) {
				results <- waitingCall("http://"+server.addr+floodCallPath, c.from(i), sized(c.size))
			})
			refused := runtime.settled(t, c.calls, results)
			running, state := server.alive(t)
			if !running {
				t.Fatalf("the waiting calls stopped the server: %s", state)
			}
			held := c.calls - len(refused)
			t.Logf("%s: %d run, %d refused, most memory %s of %d", name, held, len(refused), server.peak(t), floodMemory)
			if held > c.mostRun {
				t.Errorf("%d calls run at once, want at most %d", held, c.mostRun)
			}
			wantToldToTryAgain(t, refused)
			time.Sleep(2 * time.Second) // for the project's limit of calls to recover
			if c.smallGetIn {
				wantSmallCallsIn(t, server)
			}
			runtime.answerAll(t, held, results)
			if got := calls(server.addr, c.from(0), 1, 1<<20, 0); got[http.StatusOK] != 1 {
				t.Errorf("a 1 MiB call after they ended: %v", got)
			}
		})
	}
}

func wantSmallCallsIn(t *testing.T, server floodServer) {
	t.Helper()
	if got := calls(server.addr, floodCaller, 20, 1<<10, 0); got[http.StatusOK] != 20 {
		t.Errorf("20 small calls beside the waiting ones: %v", got)
	}
}

// sendWaitingCalls starts n calls, below the project's own limit of calls a second,
// and checks all the while that the server lives.
func sendWaitingCalls(t *testing.T, server floodServer, n int, send func(int)) {
	t.Helper()
	for i := range n {
		go send(i)
		if i%40 != 39 {
			continue
		}
		time.Sleep(500 * time.Millisecond)
		if running, state := server.alive(t); !running {
			t.Fatalf("the server stopped after %d waiting calls: %s", i+1, state)
		}
	}
}

// callAllDay is the customer's own server, calling from one address until told to stop.
func callAllDay(addr string, stop <-chan struct{}, made *atomic.Int32, into *answers) {
	for {
		select {
		case <-stop:
			return
		case <-time.After(100 * time.Millisecond):
			made.Add(1)
			call(addr, floodCallPath, floodCaller, 16<<10, 0, into)
		}
	}
}

// callInRounds makes the bursts of another project early, in the middle and late in the flood.
func callInRounds(t *testing.T, addr string) {
	for _, after := range []time.Duration{20 * time.Second, 70 * time.Second, 70 * time.Second} {
		time.Sleep(after)
		burst := callsOf(burstCallPath, addr, "198.51.100.10", 200, 1<<10, 0)
		// 429 is that project's own limit: 200 at once are more than its 100 calls a second.
		t.Logf("200 parallel 1 KB calls: %v", burst)
		if burst[http.StatusOK]+burst[http.StatusTooManyRequests] != 200 || burst[http.StatusOK] < 100 {
			t.Errorf("200 parallel calls of one address got %v", burst)
		}
		time.Sleep(3 * time.Second)
		phones := callsOf(burstCallPath, addr, "198.51.100.20", 50, 1<<20, phoneBytesASecond)
		t.Logf("50 calls of 1 MiB at 1 Mbit: %v", phones)
		if phones[http.StatusOK] != 50 {
			t.Errorf("50 slow 1 MiB calls of one address got %v", phones)
		}
	}
}
