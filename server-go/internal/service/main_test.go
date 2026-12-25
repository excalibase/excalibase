package service

import (
	"fmt"
	"os"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/testutil/proxyexec"
)

// The catalogue ships with no published image digests until the image publish
// workflow has run and the digests have been recorded. Provisioning refuses an
// unpublished major on purpose; these suites are about everything downstream
// of that, so they run against a catalogue whose majors are all published.
// The refusals themselves are covered in internal/config.
// atExit holds what a build-tagged file needs removed after the run.
var atExit []func()

func TestMain(m *testing.M) {
	restore := config.PublishPostgresCatalogForTest()
	code := m.Run()
	// A command a fake engine saw that the single host's proxy refuses fails the run (EXC-1232).
	for _, refusal := range proxyexec.Refusals() {
		fmt.Fprintln(os.Stderr, "FAIL:", refusal)
		code = 1
	}
	for _, remove := range atExit {
		remove()
	}
	restore()
	os.Exit(code)
}
