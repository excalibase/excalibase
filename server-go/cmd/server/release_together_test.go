package main

import (
	"testing"
	"time"
)

// A release that waits for long work must not hold the next one back past the pod's time to stop.
func TestReleaseTogetherRunsThemSideBySideAndWaitsForAll(t *testing.T) {
	secondStarted, finished := make(chan struct{}), make(chan struct{})
	ended := 0
	release := releaseTogether(
		func() {
			select {
			case <-secondStarted:
				ended++
			case <-time.After(2 * time.Second):
			}
		},
		func() { close(secondStarted) },
	)
	go func() {
		release()
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("did not return")
	}
	if ended != 1 {
		t.Fatal("the second release waited for the first")
	}
}
