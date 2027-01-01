package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"
)

// servedUnder answers with the name an app's copies carry; empty is the app's own.
type servedUnder struct {
	fakeRestarts
	name string
	err  error
}

func (s *servedUnder) AppServedName(_ context.Context, _, _, appName string) (string, error) {
	if s.name == "" {
		return appName, s.err
	}
	return s.name, s.err
}

// shownURL is the address in the answer about one app, or in a list of one.
func shownURL(t *testing.T, r chi.Router, method, path string, body any, version int) string {
	t.Helper()
	w := doAppRequestWithVersion(t, r, method, path, body, version)
	answer := bytes.Trim(bytes.TrimSpace(w.Body.Bytes()), "[]")
	var app struct{ ID, URL string }
	if err := json.Unmarshal(answer, &app); err != nil || app.ID == "" || w.Code != http.StatusOK {
		t.Fatalf("%s %s: %d %s (%v)", method, path, w.Code, answer, err)
	}
	return app.URL
}

// The address shown is the one that answers, on the list, on the app's page and in the answer to the rename itself.
func TestAnAppShowsTheAddressThatAnswers(t *testing.T) {
	runtime := &servedUnder{}
	r, _ := restartsRouter(t, runtime)
	created := createAppForTest(t, r)
	list := "/api/projects/" + appTestProject + "/apps/"
	page := list + created.ID + "/"
	address := func(name string) string {
		url, err := testAppRoute.URL(name, appTestProject)
		if err != nil {
			t.Fatal(err)
		}
		return url
	}
	for step, tt := range []struct {
		when, name, served string
		err                error
		want               string
	}{
		{"never renamed", created.Name, "", nil, address(created.Name)},
		{"renamed and not deployed since", "shop", created.Name, nil, address(created.Name)},
		{"deployed under the new name", "shop", "", nil, address("shop")},
		{"nobody can say which answers", "shop", "", errors.New("the cluster is away"), ""},
	} {
		runtime.name, runtime.err = tt.served, tt.err
		for what, got := range map[string]string{
			"rename": shownURL(t, r, http.MethodPatch, page, map[string]any{"name": tt.name}, created.Version+step),
			"page":   shownURL(t, r, http.MethodGet, page, nil, 0),
			"list":   shownURL(t, r, http.MethodGet, list, nil, 0),
		} {
			if got != tt.want {
				t.Errorf("%s, %s: %q, want %q", tt.when, what, got, tt.want)
			}
		}
	}
}
