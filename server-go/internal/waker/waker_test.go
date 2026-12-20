package waker

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"sync"
	"testing"
	"time"
)

// plane is the control plane: routed ports, and scripted wake answers.
type plane struct {
	mu        sync.Mutex
	routed    []int
	reported  [][]int
	answers   []wakeAnswer
	wakes     int
	release   chan struct{}
	lastAsked int
}

type wakeAnswer struct {
	address string
	err     error
}

func (p *plane) Routes(_ context.Context, listening []int) ([]int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reported = append(p.reported, listening)
	return append([]int(nil), p.routed...), nil
}

func (p *plane) Wake(ctx context.Context, port int) (string, error) {
	if p.release != nil {
		select {
		case <-p.release:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.wakes++
	p.lastAsked = port
	answer := p.answers[0]
	if len(p.answers) > 1 {
		p.answers = p.answers[1:]
	}
	return answer.address, answer.err
}

func (p *plane) wakeCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.wakes
}

// echoDatabase answers each line with "db:" and the line.
func echoDatabase(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				scanner := bufio.NewScanner(conn)
				for scanner.Scan() {
					_, _ = fmt.Fprintf(conn, "db:%s\n", scanner.Text())
				}
			}()
		}
	}()
	return listener.Addr().String()
}

// freePort is a port nothing listens on, below the range the system hands out for port 0: the test's own fake database
// listens on such a port, and must never be given the one the waker is about to open.
func freePort(t *testing.T) int {
	t.Helper()
	for range 100 {
		port := 12000 + rand.IntN(18000)
		listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			continue
		}
		_ = listener.Close()
		return port
	}
	t.Fatal("no free port")
	return 0
}

func testConfig() Config {
	return Config{
		Poll: 20 * time.Millisecond, Hold: 2 * time.Second, Retry: 10 * time.Millisecond, Grace: time.Second,
		PerPort: 4, Total: 8,
		Listen: func(port int) (net.Listener, error) { return net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)) },
		Dial: func(ctx context.Context, address string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "tcp", address)
		},
	}
}

func startWaker(t *testing.T, p *plane, cfg Config) *Waker {
	t.Helper()
	w, err := New(p, cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := w.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	go w.Run(ctx)
	return w
}

// talk connects to port, sends a line and returns the answer, or the error.
func talk(port int, line string) (string, error) {
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := fmt.Fprintf(conn, "%s\n", line); err != nil {
		return "", err
	}
	answer, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return "", err
	}
	return answer, nil
}

func TestWaker_HoldsAClientWakesTheDatabaseAndHandsItOver(t *testing.T) {
	number := freePort(t)
	p := &plane{routed: []int{number}, answers: []wakeAnswer{{err: ErrWait}, {err: ErrWait}, {address: echoDatabase(t)}}}
	startWaker(t, p, testConfig())
	answer, err := talk(number, "select 1")
	if err != nil || answer != "db:select 1\n" {
		t.Fatalf("answer %q, %v", answer, err)
	}
	if p.wakeCount() != 3 || p.lastAsked != number {
		t.Fatalf("wakes %d for %d", p.wakeCount(), p.lastAsked)
	}
}

func TestWaker_ClientsArrivingTogetherShareOneWake(t *testing.T) {
	number := freePort(t)
	p := &plane{routed: []int{number}, answers: []wakeAnswer{{address: echoDatabase(t)}}, release: make(chan struct{})}
	startWaker(t, p, testConfig())
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if answer, err := talk(number, fmt.Sprint(i)); err != nil || answer != fmt.Sprintf("db:%d\n", i) {
				errs <- fmt.Errorf("client %d: %q, %v", i, answer, err)
			}
		}()
	}
	time.Sleep(100 * time.Millisecond)
	close(p.release)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if p.wakeCount() != 1 {
		t.Fatalf("woke %d times", p.wakeCount())
	}
}

// Within the grace a woken database's address is reused; after it, asked again.
func TestWaker_ReusesTheAnswerForTheGraceOnly(t *testing.T) {
	number := freePort(t)
	p := &plane{routed: []int{number}, answers: []wakeAnswer{{address: echoDatabase(t)}}}
	cfg := testConfig()
	cfg.Grace = 300 * time.Millisecond
	startWaker(t, p, cfg)
	for range 2 {
		if _, err := talk(number, "x"); err != nil {
			t.Fatal(err)
		}
	}
	if p.wakeCount() != 1 {
		t.Fatalf("woke %d times within the grace", p.wakeCount())
	}
	time.Sleep(400 * time.Millisecond)
	if _, err := talk(number, "x"); err != nil || p.wakeCount() != 2 {
		t.Fatalf("after the grace: wakes %d, %v", p.wakeCount(), err)
	}
}

func TestWaker_DropsTheClientWhenNoDatabaseSleepsThere(t *testing.T) {
	number := freePort(t)
	p := &plane{routed: []int{number}, answers: []wakeAnswer{{err: ErrGone}}}
	startWaker(t, p, testConfig())
	if answer, err := talk(number, "x"); err == nil {
		t.Fatalf("answered %q", answer)
	}
	if p.wakeCount() != 1 {
		t.Fatalf("asked %d times after gone", p.wakeCount())
	}
}

// A database that does not wake within the hold drops the client, and a later
// client starts a fresh wake.
func TestWaker_DropsTheClientAfterTheHold(t *testing.T) {
	number := freePort(t)
	p := &plane{routed: []int{number}, answers: []wakeAnswer{{err: errors.New("resize refused")}}}
	cfg := testConfig()
	cfg.Hold = 150 * time.Millisecond
	startWaker(t, p, cfg)
	start := time.Now()
	if _, err := talk(number, "x"); err == nil {
		t.Fatal("answered")
	}
	if held := time.Since(start); held < 100*time.Millisecond || held > time.Second {
		t.Fatalf("held %v", held)
	}
	time.Sleep(100 * time.Millisecond)
	before := p.wakeCount()
	_, _ = talk(number, "x")
	if p.wakeCount() <= before {
		t.Fatal("a later client did not start a fresh wake")
	}
}

func TestWaker_CapsTheClientsHeld(t *testing.T) {
	for name, caps := range map[string]struct{ perPort, total, ports int }{
		"on a port":     {perPort: 1, total: 8, ports: 1},
		"on the server": {perPort: 1, total: 1, ports: 2},
	} {
		t.Run(name, func(t *testing.T) {
			numbers := []int{freePort(t)}
			if caps.ports == 2 {
				numbers = append(numbers, freePort(t))
			}
			p := &plane{routed: numbers, answers: []wakeAnswer{{address: echoDatabase(t)}}, release: make(chan struct{})}
			cfg := testConfig()
			cfg.PerPort, cfg.Total = caps.perPort, caps.total
			startWaker(t, p, cfg)
			first := make(chan error, 1)
			go func() {
				_, err := talk(numbers[0], "first")
				first <- err
			}()
			time.Sleep(100 * time.Millisecond)
			start := time.Now()
			if _, err := talk(numbers[len(numbers)-1], "second"); err == nil || time.Since(start) > time.Second {
				t.Fatalf("a client over the cap was held: %v", err)
			}
			close(p.release)
			if err := <-first; err != nil {
				t.Fatalf("the held client: %v", err)
			}
		})
	}
}

// A client that finishes sending still gets the database's answer.
func TestWaker_KeepsTheAnswerFlowingAfterTheClientFinishesSending(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = bufio.NewReader(conn).ReadString(0)
		_, _ = conn.Write([]byte("done\n"))
	}()
	number := freePort(t)
	startWaker(t, &plane{routed: []int{number}, answers: []wakeAnswer{{address: listener.Addr().String()}}}, testConfig())
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", number))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = conn.Write([]byte("all of it"))
	_ = conn.(*net.TCPConn).CloseWrite()
	if answer, err := bufio.NewReader(conn).ReadString('\n'); answer != "done\n" {
		t.Fatalf("answer %q, %v", answer, err)
	}
}

func TestWaker_ListensOnTheRoutedPortsAndReportsThem(t *testing.T) {
	a, b := freePort(t), freePort(t)
	p := &plane{routed: []int{a, b}}
	cfg := testConfig()
	var listens sync.Map
	listen := cfg.Listen
	cfg.Listen = func(port int) (net.Listener, error) {
		if _, again := listens.LoadOrStore(port, true); again {
			t.Errorf("listened on %d twice", port)
		}
		return listen(port)
	}
	w := startWaker(t, p, cfg)
	if got := w.Listening(); len(got) != 2 {
		t.Fatalf("listening %v", got)
	}
	p.mu.Lock()
	p.routed = []int{b}
	p.mu.Unlock()
	deadline := time.Now().Add(2 * time.Second)
	for len(w.Listening()) != 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := w.Listening(); len(got) != 1 || got[0] != b {
		t.Fatalf("listening %v", got)
	}
	if _, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", a), 200*time.Millisecond); err == nil {
		t.Fatal("still listening on a port no longer routed")
	}
	for time.Now().Before(deadline.Add(time.Second)) {
		p.mu.Lock()
		last := p.reported[len(p.reported)-1]
		p.mu.Unlock()
		if len(last) == 1 && last[0] == b {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the next report did not name only the port listened on")
}

// A client handed over keeps its connection when the port stops being routed.
func TestWaker_AHandedOverClientOutlivesItsListener(t *testing.T) {
	number := freePort(t)
	p := &plane{routed: []int{number}, answers: []wakeAnswer{{address: echoDatabase(t)}}}
	w := startWaker(t, p, testConfig())
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", number))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	reader := bufio.NewReader(conn)
	_, _ = fmt.Fprintln(conn, "one")
	if answer, _ := reader.ReadString('\n'); answer != "db:one\n" {
		t.Fatalf("answer %q", answer)
	}
	p.mu.Lock()
	p.routed = nil
	p.mu.Unlock()
	deadline := time.Now().Add(2 * time.Second)
	for len(w.Listening()) != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	_, _ = fmt.Fprintln(conn, "two")
	if answer, _ := reader.ReadString('\n'); answer != "db:two\n" {
		t.Fatalf("answer after the listener closed %q", answer)
	}
}

func TestNew_RefusesMissingBounds(t *testing.T) {
	if _, err := New(&plane{}, Config{}); err == nil {
		t.Fatal("no bounds accepted")
	}
	cfg := testConfig()
	cfg.Total = cfg.PerPort - 1
	if _, err := New(&plane{}, cfg); err == nil {
		t.Fatal("a total below the per-port cap accepted")
	}
	if _, err := New(nil, testConfig()); err == nil {
		t.Fatal("no control plane accepted")
	}
}

// With no client left to hold, a wake stops asking.
func TestWaker_StopsAskingOnceTheHoldIsOver(t *testing.T) {
	number := freePort(t)
	p := &plane{routed: []int{number}, answers: []wakeAnswer{{err: ErrWait}}}
	cfg := testConfig()
	cfg.Hold = 100 * time.Millisecond
	startWaker(t, p, cfg)
	_, _ = talk(number, "x")
	time.Sleep(100 * time.Millisecond)
	settled := p.wakeCount()
	time.Sleep(100 * time.Millisecond)
	if p.wakeCount() != settled {
		t.Fatalf("still asking: %d then %d", settled, p.wakeCount())
	}
}
