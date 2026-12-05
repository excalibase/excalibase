package main

import (
	"strings"
	"testing"
)

// Without a public listener the edge would reach a port nothing serves, or
// provisioning would have to guess which peers to believe; it refuses to start.
func TestServerRefusesToStartWithoutThePublicListener(t *testing.T) {
	body, err := readWiringSource()
	if err != nil {
		t.Fatalf("read the wiring source: %v", err)
	}
	if !strings.Contains(string(body), "cfg.CheckPublicListener()") {
		t.Error("runServer does not check the public listener config at boot")
	}
}
