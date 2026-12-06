package k8s

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

const noindexRule = `http-after-response set-header X-Robots-Tag "noindex, nofollow"`

func ingressSnippet(t *testing.T, route AppRouteOptions, preview bool) string {
	t.Helper()
	app := minimalApp()
	if preview {
		app.ID, app.Name, app.PreviewOf = apphost.PreviewAppID("abc"), previewTestName, "app-01H"
	}
	workload := renderWithRouteFor(t, app, route)
	return workload.Ingress.Annotations[snippetKey]
}

// A preview's link must not end up in a search index, so its edge route sets the header whatever the app answers.
func TestAPreviewsRouteSendsNoindexOnEveryTLSPath(t *testing.T) {
	routes := map[string]AppRouteOptions{"issuer": testRoute, "wildcard": wildcardRoute()}
	for name, route := range routes {
		if snippet := ingressSnippet(t, route, true); !strings.Contains(snippet, noindexRule) {
			t.Errorf("%s: the preview's route lacks noindex: %q", name, snippet)
		}
	}
}

func TestAWildcardPreviewKeepsNoindexBesideTheRedirect(t *testing.T) {
	snippet := ingressSnippet(t, wildcardRoute(), true)
	if !strings.Contains(snippet, noindexRule) || !strings.Contains(snippet, httpsRedirectSnippet) {
		t.Fatalf("the rules did not compose: %q", snippet)
	}
}

func TestAnOrdinaryAppIsNotMarkedNoindex(t *testing.T) {
	for name, route := range map[string]AppRouteOptions{"issuer": testRoute, "wildcard": wildcardRoute()} {
		if snippet := ingressSnippet(t, route, false); strings.Contains(snippet, "X-Robots-Tag") {
			t.Errorf("%s: an ordinary app was marked noindex: %q", name, snippet)
		}
	}
}

// http-response misses what the proxy answers itself (the https redirect, a deny, a 503); http-after-response covers every answer.
func TestNoindexUsesTheRuleThatCoversProxyAnswersToo(t *testing.T) {
	snippet := ingressSnippet(t, wildcardRoute(), true)
	if strings.Contains(snippet, "http-response set-header X-Robots-Tag") || !strings.Contains(snippet, "http-after-response set-header X-Robots-Tag") {
		t.Fatalf("snippet %q", snippet)
	}
}
