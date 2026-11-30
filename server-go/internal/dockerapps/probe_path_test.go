package dockerapps

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/engineproxy"
)

// The engine proxy admits one exec into an app, named by path; the probe this runtime runs is that path.
func TestTheProbeIsTheOneExecTheEngineProxyAdmitsIntoAnApp(t *testing.T) {
	if probePath != engineproxy.AppProbePath {
		t.Fatalf("probe path %q, but the engine proxy admits %q", probePath, engineproxy.AppProbePath)
	}
	if labelApp != engineproxy.AppLabel {
		t.Fatalf("app label %q, but the engine proxy reads %q", labelApp, engineproxy.AppLabel)
	}
}
