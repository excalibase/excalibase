// Package ours remembers, while a step runs, which of our own services (cluster, vault, object storage) gave it no answer.
// The clients say so themselves, so neither the step nor its error has to, and nobody has to ask afterwards.
package ours

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"slices"
	"sync"
	"time"
)

// silence is how long a request may be without a sign of life before a step whose time is up puts it down to the service.
const silence = 5 * time.Second

type call struct {
	what    string
	moved   time.Time // the last sign of life; zero while nothing is asked of the service
	sending bool      // it waits for us: the next piece of what we send is not there yet
	lost    bool
	over    bool // it failed, or its answer was put away: the same request again takes its place
}

// Record is what one run of a step heard of our services.
type Record struct {
	mu    sync.Mutex
	ended func() error       // the step's own context: why it ended, or nil
	calls map[string][]*call // by request, so an answer to another one does not excuse it; several when asked at once
	cut   string
}

type key struct{}

// Watch gives a step's context its record.
func Watch(step context.Context) (context.Context, *Record) {
	r := &Record{ended: step.Err, calls: map[string][]*call{}}
	return context.WithValue(step, key{}, r), r
}

// Lost names a service that gave no answer, or "".
func (r *Record) Lost() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, alike := range r.calls {
		for _, c := range alike {
			if c.lost || !c.moved.IsZero() && !c.sending && time.Since(c.moved) >= silence {
				return c.what
			}
		}
	}
	return ""
}

// Broken names a command in a pod that broke off without its result: ours or the customer's, nobody can tell.
func (r *Record) Broken() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cut
}

// Cut notes such a command.
func Cut(ctx context.Context, what string) {
	if r, ok := ctx.Value(key{}).(*Record); ok {
		r.mu.Lock()
		r.cut = what
		r.mu.Unlock()
	}
}

func (r *Record) set(c *call, change func(*call)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	change(c)
}

// failed says whether err means "no answer": a request that was only called off does not.
func (r *Record) failed(req context.Context, c *call, err error) bool {
	switch {
	case req.Err() == nil:
		return !errors.Is(err, context.Canceled)
	case r.ended() == nil && errors.Is(req.Err(), context.DeadlineExceeded):
		return true // the time the step itself gave this one request
	}
	return !c.sending && time.Since(c.moved) >= silence
}

// Transport is the one way to a service of ours; what names it.
func Transport(what string, next http.RoundTripper) http.RoundTripper {
	return transport{what, next}
}

type transport struct {
	what string
	next http.RoundTripper
}

func (t transport) RoundTrip(req *http.Request) (*http.Response, error) {
	r, ok := req.Context().Value(key{}).(*Record)
	if !ok {
		return t.next.RoundTrip(req)
	}
	c := &call{what: t.what, moved: time.Now()}
	r.mu.Lock()
	name := req.Method + " " + req.URL.Host + req.URL.RequestURI()
	// It takes the place of those that ended. One still under way stays: the answer to this one says nothing about it.
	r.calls[name] = append(slices.DeleteFunc(r.calls[name], func(old *call) bool { return old.over }), c)
	r.mu.Unlock()
	trace := &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { r.set(c, func(c *call) { c.moved = time.Now() }) },
		WroteRequest: func(sent httptrace.WroteRequestInfo) {
			if sent.Err == nil { // called off is no sign of life
				r.set(c, func(c *call) { c.moved = time.Now() })
			}
		},
	}
	out := req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
	if req.Body != nil && req.Body != http.NoBody {
		out.Body = sent{req.Body, r, c}
	}
	resp, err := t.next.RoundTrip(out)
	r.set(c, func(c *call) {
		c.lost = err != nil && r.failed(req.Context(), c, err) || err == nil && noAnswer(resp.StatusCode)
		c.moved, c.over = time.Time{}, err != nil
	})
	if err == nil && resp.StatusCode != http.StatusSwitchingProtocols {
		resp.Body = body{resp.Body, r, c, req}
	}
	return resp, err
}

// noAnswer: "I cannot just now" is no answer, every other no is one.
func noAnswer(status int) bool {
	return status >= 500 || status == http.StatusTooManyRequests || status == http.StatusRequestTimeout
}

// sent notes each piece of a request that the service took.
type sent struct {
	io.ReadCloser
	r *Record
	c *call
}

func (s sent) Read(p []byte) (int, error) {
	s.r.set(s.c, func(c *call) { c.sending = true })
	n, err := s.ReadCloser.Read(p)
	s.r.set(s.c, func(c *call) {
		c.sending = false
		if !c.moved.IsZero() {
			c.moved = time.Now()
		}
	})
	return n, err
}

func (b body) Close() error {
	b.r.set(b.c, func(c *call) { c.over = true })
	return b.ReadCloser.Close()
}

// body notes an answer that breaks off or falls silent half way. Only a read that waits is a question: a step that is
// slow with what it has is not the service's silence.
type body struct {
	io.ReadCloser
	r   *Record
	c   *call
	req *http.Request
}

func (b body) Read(p []byte) (int, error) {
	b.r.set(b.c, func(c *call) { c.moved, c.sending = time.Now(), false })
	n, err := b.ReadCloser.Read(p)
	b.r.set(b.c, func(c *call) {
		if err != nil && !errors.Is(err, io.EOF) && b.r.failed(b.req.Context(), c, err) {
			c.lost = true
		}
		c.moved = time.Time{}
	})
	return n, err
}
