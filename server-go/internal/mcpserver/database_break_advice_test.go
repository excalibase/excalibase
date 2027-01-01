package mcpserver

import (
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/dbconn"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/sitebuilds"
)

// EXC-1473: a list of keys that could not be read is not an empty one, or the agent makes a second key.
func TestProjectInfoOverABrokenDatabaseDoesNotSayNoKeyExists(t *testing.T) {
	info := func(status int, body string) string {
		routes := newFakeRoutes()
		routes.on(http.MethodGet, projectsA+"/info/", 200, `{"projectId":"`+testProjectA+`","projectName":"notes","orgSlug":"acme"}`)
		routes.on(http.MethodGet, projectsA+"/sdk-keys/", status, body)
		res := callTool(t, session(t, routes, &recordingAudit{}, writeCaller()), "get_project_info", map[string]any{"project_id": testProjectA})
		if res.IsError {
			t.Fatalf("result = %s", resultText(res))
		}
		return resultText(res)
	}
	broken := info(503, `{"error":"`+dbconn.Lost+`"}`)
	if !strings.Contains(broken, "publishableKeysError") || !strings.Contains(broken, dbconn.Lost) {
		t.Errorf("the reason is missing: %s", broken)
	}
	for _, untrue := range []string{"No publishable key exists", "publishableKeysNote", `"publishableKeys"`} {
		if strings.Contains(broken, untrue) {
			t.Errorf("a failed read says %q: %s", untrue, broken)
		}
	}
	if none := info(200, `{"keys":[]}`); !strings.Contains(none, "No publishable key exists yet") {
		t.Errorf("a project without a key is told nothing: %s", none)
	}
}

// EXC-1473: a break is not an install without git builds, so nobody is told to build the image or the site themselves.
func TestABuildToolOverABrokenDatabaseGivesNoBuildAdvice(t *testing.T) {
	for _, sentence := range []string{dbconn.Lost, domain.MsgNotJudged, "service temporarily unavailable", ""} {
		broken := &RouteError{Status: http.StatusServiceUnavailable, Message: sentence}
		for name, got := range map[string]error{"app": appBuildFailure(broken), "site": siteBuildFailure(broken)} {
			if got.Error() != broken.Error() {
				t.Errorf("%s: %v", name, got)
			}
		}
	}
	for _, reason := range []error{sitebuilds.ErrUnavailable, sitebuilds.ErrSingleHost, sitebuilds.ErrAppBuildsOff} {
		none := &RouteError{Status: http.StatusServiceUnavailable, Message: reason.Error()}
		if got := appBuildFailure(none).Error(); !strings.Contains(got, reason.Error()) || !strings.Contains(got, "deploy_app") {
			t.Errorf("app: %s", got)
		}
		if got := siteBuildFailure(none).Error(); !strings.Contains(got, reason.Error()) || !strings.Contains(got, "kind site") {
			t.Errorf("site: %s", got)
		}
	}
}
