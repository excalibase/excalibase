package mcpserver

import (
	"github.com/excalibase/provisioning-poc/internal/features"
)

// fieldCase is one answer carrying every field the descriptions promise.
type fieldCase struct {
	tool     string
	features []features.Feature
	setup    func(f *fakeRoutes)
	// present are dotted paths that must reach the agent.
	present []string
	// absent are dotted paths that must not reach the agent.
	absent []string
}

func lookup(value any, path string) bool {
	for _, key := range splitPath(path) {
		object, ok := value.(map[string]any)
		if !ok {
			return false
		}
		if value, ok = object[key]; !ok {
			return false
		}
	}
	return true
}

func splitPath(path string) []string {
	var parts []string
	start := 0
	for i := 0; i <= len(path); i++ {
		if i == len(path) || path[i] == '.' {
			parts = append(parts, path[start:i])
			start = i + 1
		}
	}
	return parts
}
