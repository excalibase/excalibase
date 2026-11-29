package main

import (
	"testing"
	"time"
)

func TestStreamGate_EndsOnceAndTellsEveryWaiter(t *testing.T) {
	gate := newStreamGate()
	select {
	case <-gate.Done():
		t.Fatal("the gate is closed before anything ended it")
	default:
	}
	gate.End()
	gate.End()
	select {
	case <-gate.Done():
	case <-time.After(time.Second):
		t.Fatal("End did not close the gate")
	}
}

func TestStreamGate_NilNeverEnds(t *testing.T) {
	var gate *streamGate
	if gate.Done() != nil {
		t.Fatal("a nil gate must give a nil channel, which never fires")
	}
}
