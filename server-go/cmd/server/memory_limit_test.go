package main

import (
	"os"
	"strings"
	"testing"
)

// EXC-1419: sign-ins with a former hash take 64 MiB each, one after another from
// the waiting line. Without a soft limit the collector lets the garbage pass a
// 256 MiB container and the kernel kills the server.
func TestTheServerGivesItsCollectorASoftMemoryLimit(t *testing.T) {
	source, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	body := string(source)
	start := strings.Index(body, "\nfunc runServer(")
	if start < 0 || !strings.Contains(body[start:start+400], "applyMemoryLimit(os.Getenv)") {
		t.Fatal("runServer does not set the soft memory limit before it serves")
	}
}

func TestAChosenMemoryLimitIsLeftAlone(t *testing.T) {
	if limit, ok := applyMemoryLimit(func(string) string { return "900MiB" }); ok {
		t.Fatalf("GOMEMLIMIT was overridden with %d", limit)
	}
}
