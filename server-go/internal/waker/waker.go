package waker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"slices"
	"sync"
	"time"
)

// Config bounds the waker.
type Config struct {
	// Poll is how often the waker asks for its routes.
	Poll time.Duration
	// Hold is how long a client is held while its database wakes.
	Hold time.Duration
	// Retry spaces the asks of a wake that has to wait.
	Retry time.Duration
	// Grace is how long a woken database's address is used for clients that
	// still arrive here, before the waker asks again.
	Grace time.Duration
	// PerPort and Total cap the clients held at once.
	PerPort int
	Total   int
	Listen  func(port int) (net.Listener, error)
	Dial    func(ctx context.Context, address string) (net.Conn, error)
}

func (c Config) validate() error {
	if c.Poll <= 0 || c.Hold <= 0 || c.Retry <= 0 || c.Grace <= 0 || c.PerPort < 1 || c.Total < c.PerPort || c.Listen == nil || c.Dial == nil {
		return errors.New("waker: every bound, a listen and a dial are required")
	}
	return nil
}

// Waker listens on the ports routed to its server.
type Waker struct {
	plane ControlPlane
	cfg   Config
	total chan struct{}
	mu    sync.Mutex
	ports map[int]*port
}

type port struct {
	number   int
	listener net.Listener
	held     chan struct{}
	mu       sync.Mutex
	wake     *wakeCall
}

// wakeCall is one wake of a port's database, shared by every client it holds.
type wakeCall struct {
	done    chan struct{}
	address string
	err     error
	at      time.Time
}

// New returns the waker.
func New(plane ControlPlane, cfg Config) (*Waker, error) {
	if plane == nil {
		return nil, errors.New("waker: a control plane is required")
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return &Waker{plane: plane, cfg: cfg, total: make(chan struct{}, cfg.Total), ports: map[int]*port{}}, nil
}

// Run keeps the listeners in step with the routes until ctx ends, then closes them.
func (w *Waker) Run(ctx context.Context) {
	ticker := time.NewTicker(w.cfg.Poll)
	defer ticker.Stop()
	defer w.closeAll()
	for {
		if err := w.Sync(ctx); err != nil {
			log.Printf("waker: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Listening is the ports listened on, in order.
func (w *Waker) Listening() []int {
	w.mu.Lock()
	defer w.mu.Unlock()
	ports := make([]int, 0, len(w.ports))
	for number := range w.ports {
		ports = append(ports, number)
	}
	slices.Sort(ports)
	return ports
}

// Sync reports the ports listened on, then listens on the routed ones and
// stops listening on the rest. Clients already held or handed over carry on.
func (w *Waker) Sync(ctx context.Context) error {
	routed, err := w.plane.Routes(ctx, w.Listening())
	if err != nil {
		return fmt.Errorf("routes: %w", err)
	}
	wanted := map[int]bool{}
	for _, number := range routed {
		wanted[number] = true
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for number, open := range w.ports {
		if !wanted[number] {
			_ = open.listener.Close()
			delete(w.ports, number)
		}
	}
	for number := range wanted {
		if _, open := w.ports[number]; open {
			continue
		}
		listener, err := w.cfg.Listen(number)
		if err != nil {
			log.Printf("waker: listen on %d: %v", number, err)
			continue
		}
		opened := &port{number: number, listener: listener, held: make(chan struct{}, w.cfg.PerPort)}
		w.ports[number] = opened
		go w.accept(ctx, opened)
	}
	return nil
}

func (w *Waker) closeAll() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for number, open := range w.ports {
		_ = open.listener.Close()
		delete(w.ports, number)
	}
}

func (w *Waker) accept(ctx context.Context, p *port) {
	for {
		conn, err := p.listener.Accept()
		if err != nil {
			return
		}
		go w.serve(ctx, p, conn)
	}
}

func (w *Waker) serve(ctx context.Context, p *port, conn net.Conn) {
	address, err := w.hold(ctx, p)
	if err != nil {
		log.Printf("waker: port %d: %v", p.number, err)
		_ = conn.Close()
		return
	}
	upstream, err := w.cfg.Dial(ctx, address)
	if err != nil {
		log.Printf("waker: port %d: reach the woken database: %v", p.number, err)
		_ = conn.Close()
		return
	}
	splice(conn, upstream)
}

// hold takes a held-client slot and waits for the port's database to answer.
func (w *Waker) hold(ctx context.Context, p *port) (string, error) {
	if !take(w.total) {
		return "", errors.New("too many clients held on this server")
	}
	defer func() { <-w.total }()
	if !take(p.held) {
		return "", errors.New("too many clients held on this port")
	}
	defer func() { <-p.held }()
	call := w.wakeOf(ctx, p)
	timer := time.NewTimer(w.cfg.Hold)
	defer timer.Stop()
	select {
	case <-call.done:
		return call.address, call.err
	case <-timer.C:
		return "", errors.New("the database did not wake in time")
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func take(slots chan struct{}) bool {
	select {
	case slots <- struct{}{}:
		return true
	default:
		return false
	}
}

// wakeOf joins the port's wake under way, reuses a recent answer, or starts one.
func (w *Waker) wakeOf(ctx context.Context, p *port) *wakeCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	if call := p.wake; call != nil && !call.over(w.cfg.Grace) {
		return call
	}
	call := &wakeCall{done: make(chan struct{})}
	p.wake = call
	go w.runWake(ctx, p.number, call)
	return call
}

// over: the call ended in an error, or its answer is older than grace.
func (c *wakeCall) over(grace time.Duration) bool {
	select {
	case <-c.done:
		return c.err != nil || time.Since(c.at) >= grace
	default:
		return false
	}
}

func (w *Waker) runWake(ctx context.Context, number int, call *wakeCall) {
	defer close(call.done)
	deadline := time.Now().Add(w.cfg.Hold)
	for {
		address, err := w.plane.Wake(ctx, number)
		if err == nil || errors.Is(err, ErrGone) || time.Now().After(deadline) {
			call.address, call.err, call.at = address, err, time.Now()
			return
		}
		if !errors.Is(err, ErrWait) {
			log.Printf("waker: wake port %d: %v", number, err)
		}
		select {
		case <-ctx.Done():
			call.err, call.at = ctx.Err(), time.Now()
			return
		case <-time.After(w.cfg.Retry):
		}
	}
}

// splice copies both ways until each side has finished, then closes both.
func splice(client, upstream net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)
	pipe := func(dst, src net.Conn) {
		defer wg.Done()
		_, _ = io.Copy(dst, src)
		if half, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = half.CloseWrite()
			return
		}
		_ = dst.Close()
	}
	go pipe(upstream, client)
	go pipe(client, upstream)
	wg.Wait()
	_ = client.Close()
	_ = upstream.Close()
}
