package main

import (
	"log"

	"github.com/excalibase/provisioning-poc/internal/memlimit"
)

// memorySharePercent of the container is where the collector starts working
// harder. A password check of the former cost allocates 64 MiB (EXC-1419).
const memorySharePercent = 75

// applyMemoryLimit sets the runtime's soft limit unless GOMEMLIMIT chose one.
func applyMemoryLimit(getenv func(string) string) (int64, bool) {
	limit, ok := memlimit.Apply(memorySharePercent, getenv("GOMEMLIMIT"))
	if ok {
		log.Printf("soft memory limit %d bytes, %d%% of the container's", limit, memorySharePercent)
	}
	return limit, ok
}
