package mcpserver

import "slices"

// withoutContainerReads drops the read of the containers a project may live in, which comes before a call that names
// a project (EXC-946), unless the case expects it.
func withoutContainerReads(calls []recordedCall, expect []string) []recordedCall {
	kept := make([]recordedCall, 0, len(calls))
	for _, call := range calls {
		if call.Path == "/api/projects" && !slices.Contains(expect, "GET /api/projects") {
			continue
		}
		kept = append(kept, call)
	}
	return kept
}
