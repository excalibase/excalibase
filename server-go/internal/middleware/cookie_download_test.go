package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
)

type downloadCase struct {
	name    string
	cookie  bool
	bearer  bool
	dest    string
	origin  string
	referer string
	want    int
}

func (c downloadCase) request() *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/api/provision/p/snapshot/export", nil)
	if c.cookie {
		r.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "session"})
	}
	if c.bearer {
		r.Header.Set("Authorization", "Bearer pat")
	}
	for header, value := range map[string]string{"Sec-Fetch-Dest": c.dest, "Origin": c.origin, "Referer": c.referer} {
		if value != "" {
			r.Header.Set(header, value)
		}
	}
	return r
}

func TestRequireTrustedOriginForCookieGet(t *testing.T) {
	cases := []downloadCase{
		{name: "img from a sibling app", cookie: true, dest: "image", referer: "https://app.apps.example.test/", want: http.StatusForbidden},
		{name: "fetch from a sibling app", cookie: true, dest: "empty", origin: "https://app.apps.example.test", want: http.StatusForbidden},
		{name: "iframe from a sibling app", cookie: true, dest: "iframe", referer: "https://app.apps.example.test/", want: http.StatusForbidden},
		{name: "cookie, no fetch metadata, no origin", cookie: true, want: http.StatusForbidden},
		{name: "navigation from a sibling app", cookie: true, dest: "document", referer: "https://app.apps.example.test/x", want: http.StatusForbidden},
		{name: "navigation naming no page", cookie: true, dest: "document", want: http.StatusForbidden},
		{name: "Studio link, a navigation with its referer", cookie: true, dest: "document", referer: studioOrigin + "/", want: http.StatusOK},
		{name: "Studio fetch", cookie: true, dest: "empty", origin: studioOrigin, want: http.StatusOK},
		{name: "old browser with a Studio referer", cookie: true, referer: studioOrigin + "/projects/p", want: http.StatusOK},
		{name: "bearer token from a script", cookie: true, bearer: true, dest: "empty", want: http.StatusOK},
		{name: "no cookie at all", want: http.StatusOK},
	}
	h := RequireTrustedOriginForCookieGet([]string{studioOrigin})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, c.request())
			if w.Code != c.want {
				t.Errorf("got %d, want %d", w.Code, c.want)
			}
		})
	}
}
