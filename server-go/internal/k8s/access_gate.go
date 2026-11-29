package k8s

import (
	"net/http"
	"strings"
	"sync"
)

// accessGate holds requests into a project namespace until the boot backfill
// has bound provisioning there. The backfill runs after the server is up, so
// without it a call into a namespace that predates the tenant role would fail
// forbidden for a few seconds. The zero value, and a nil gate, hold nothing.
type accessGate struct {
	mu      sync.Mutex
	armed   bool
	known   chan struct{}
	pending map[string]chan struct{}
}

// arm makes requests into namespaces wait until expect names which ones are pending.
func (g *accessGate) arm() {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.armed = true
	g.known = make(chan struct{})
	g.pending = map[string]chan struct{}{}
}

// expect records the namespaces still to be bound and opens the gate to every other.
func (g *accessGate) expect(namespaces []string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.armed {
		return
	}
	for _, name := range namespaces {
		g.pending[name] = make(chan struct{})
	}
	g.closeKnown()
}

// release lets requests into namespace through, whether or not it could be bound:
// a failed bind is then reported by the call itself rather than by waiting.
func (g *accessGate) release(namespace string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if done, ok := g.pending[namespace]; ok {
		close(done)
		delete(g.pending, namespace)
	}
}

// releaseAll opens the gate for good.
func (g *accessGate) releaseAll() {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for name, done := range g.pending {
		close(done)
		delete(g.pending, name)
	}
	g.closeKnown()
	g.armed = false
}

func (g *accessGate) closeKnown() {
	if g.known == nil {
		return
	}
	select {
	case <-g.known:
	default:
		close(g.known)
	}
}

// waitFor returns what a request into namespace must wait on, or nil to go ahead.
func (g *accessGate) waitFor(namespace string) (known, bound <-chan struct{}) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.armed {
		return nil, nil
	}
	select {
	case <-g.known:
		return nil, g.pending[namespace]
	default:
		return g.known, nil
	}
}

func (g *accessGate) wrap(next http.RoundTripper) http.RoundTripper {
	return gatedTransport{gate: g, next: next}
}

type gatedTransport struct {
	gate *accessGate
	next http.RoundTripper
}

func (t gatedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	namespace, scoped := namespacedResource(req.URL.Path)
	if scoped {
		if err := t.wait(req, namespace); err != nil {
			return nil, err
		}
	}
	return t.next.RoundTrip(req)
}

func (t gatedTransport) wait(req *http.Request, namespace string) error {
	known, bound := t.gate.waitFor(namespace)
	if known != nil {
		select {
		case <-known:
		case <-req.Context().Done():
			return req.Context().Err()
		}
		_, bound = t.gate.waitFor(namespace)
	}
	if bound == nil {
		return nil
	}
	select {
	case <-bound:
		return nil
	case <-req.Context().Done():
		return req.Context().Err()
	}
}

// namespacedResource returns the namespace a request path reaches into. The
// namespace object itself and the RBAC calls that bind it are not held: the
// backfill needs the second, and the first is a cluster-wide grant.
func namespacedResource(path string) (string, bool) {
	if strings.Contains(path, "/rbac.authorization.k8s.io/") {
		return "", false
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for i, part := range parts {
		if part == "namespaces" && len(parts) > i+2 {
			return parts[i+1], true
		}
	}
	return "", false
}
