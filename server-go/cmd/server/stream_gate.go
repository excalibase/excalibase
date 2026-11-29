package main

import "sync"

// streamGate is the signal that ends streams: closed once, when shutdown begins.
type streamGate struct {
	once sync.Once
	done chan struct{}
}

func newStreamGate() *streamGate { return &streamGate{done: make(chan struct{})} }

// End closes the gate; calling it again does nothing.
func (g *streamGate) End() { g.once.Do(func() { close(g.done) }) }

// Done is the channel EndStreamsOnShutdown waits on. A nil gate never ends anything.
func (g *streamGate) Done() <-chan struct{} {
	if g == nil {
		return nil
	}
	return g.done
}
