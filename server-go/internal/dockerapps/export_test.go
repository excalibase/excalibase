package dockerapps

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// NewTestHost is the runtime on the in-memory engine for tests outside this package: an app to deploy, the namespace of
// its project, and what the edge is told of it. A container of an image with "broken" in its name ends at once.
func NewTestHost(t *testing.T) (rt *Runtime, app *apphost.App, namespace string, route func() string) {
	t.Helper()
	h := newHarness(t, nil)
	h.engine.probeOK = func(c *fakeContainer) bool {
		if !strings.Contains(c.config.Image, "broken") {
			return true
		}
		c.state, c.restarts = "exited", h.rt.opts.CrashRestarts
		return false
	}
	return h.rt, freeApp(), testDB, h.route
}
