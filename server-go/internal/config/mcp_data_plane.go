package config

import (
	"os"
	"strings"
)

// mcpDataPlaneURL is an address an operator set: MCP_DATA_PLANE_URL, else an
// explicit PUBLIC_BASE_URL, never PublicBaseURL's built-in default.
func mcpDataPlaneURL() string {
	for _, key := range []string{"MCP_DATA_PLANE_URL", "PUBLIC_BASE_URL"} {
		if value := strings.TrimRight(strings.TrimSpace(os.Getenv(key)), "/"); value != "" {
			return value
		}
	}
	return ""
}
