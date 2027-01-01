package handler

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/service"
)

func TestSwitchBackOfAVersionWhoseSecretIsGoneNamesTheVariable(t *testing.T) {
	gone := &service.SecretGoneError{Names: []string{"API_KEY"}}
	chain := errors.Join(gone, errors.New(appInnerText))
	rec := postSwitchBack(switchBackRouter(&fakeSwitcher{err: chain}, nil), `{"deployId":"dep-1","allowRestart":true}`)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "API_KEY") {
		t.Errorf("switch back: %d %s", rec.Code, rec.Body)
	}
	assertNoInnerNames(t, "switch back", rec)
	redeploy := httptest.NewRecorder()
	writeAppDeployRefusal(redeploy, gone)
	if !strings.Contains(redeploy.Body.String(), "API_KEY") {
		t.Errorf("redeploy: %d %s", redeploy.Code, redeploy.Body)
	}
}

// Traffic moved and the route was not written: the customer reads that it moved and what to do.
func TestASwitchBackWhoseRouteWasNotWrittenSaysToSwitchAgain(t *testing.T) {
	err := fmt.Errorf("%w: %v", service.ErrSwitchBackRouteNotWritten, appInnerText)
	rec := postSwitchBack(switchBackRouter(&fakeSwitcher{err: err}, nil), `{"deployId":"dep-1"}`)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), service.ErrSwitchBackRouteNotWritten.Error()) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	assertNoInnerNames(t, "route not written", rec)
}
