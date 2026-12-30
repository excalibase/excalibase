package main

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
)

// EXC-1457: every route takes at most 4 MiB of request body unless it is listed here with its own limit. The
// routes come from the real router, so a new one is held to it by itself.
const everyBodyLimit = 4 << 20

const (
	studioTus = "/api/projects/{projectId}/storage/tus"
	appTus    = "/storage/v1/{projectId}/buckets/{bucket}/tus"
)

// largeBodyRoutes is what may take more. A key without a method is every method of the pattern.
var largeBodyRoutes = map[string]int64{
	"POST /api/schema/{projectId}/import":                           51 << 20, // a 50 MiB file and the form around it
	"POST /api/schema/{projectId}/import/preview":                   51 << 20,
	"POST /api/projects/{projectId}/sites/{siteId}/deploy":          2 << 30,  // the plan's own limit, in the handler
	"PUT /storage/v1/object/upload/{projectId}/{bucket}/{uploadId}": 64 << 20, // one file by upload link
	studioTus:                        10 << 20, // one part of a resumable upload
	studioTus + "/*":                 10 << 20,
	appTus:                           10 << 20,
	appTus + "/*":                    10 << 20,
	"POST /api/sites/github/webhook": 5 << 20,
	"POST /internal/runtime/projects/{projectId}/scheduler": 8 << 20,
	"POST /api/provision/{projectId}/migrations/":           10 << 20, // SQL with rows; what the edge passes
	"POST /api/provision/{projectId}/migrations/pending":    10 << 20,
}

func allowedBody(method, pattern string) (int64, bool) {
	if limit, ok := largeBodyRoutes[method+" "+pattern]; ok {
		return limit, true
	}
	if limit, ok := largeBodyRoutes[pattern]; ok {
		return limit, true
	}
	return everyBodyLimit, false
}

// answersOwnOrigins are the end-user routes: they answer a browser with their own CORS, so their refusals are theirs.
func answersOwnOrigins(pattern string) bool {
	return strings.HasPrefix(pattern, "/functions/v1/") || strings.HasPrefix(pattern, "/storage/v1/")
}

// endlessBody is a JSON object that does not end; it gives up after most bytes so a test cannot run for ever.
type endlessBody struct{ read, most int64 }

func (b *endlessBody) Read(p []byte) (int, error) {
	if b.read >= b.most {
		return 0, errors.New("the test stops here")
	}
	head := `{"projectId":"` + matrixProjectA + `","zz":"`
	if b.read < int64(len(head)) {
		n := copy(p, head[b.read:])
		b.read += int64(n)
		return n, nil
	}
	for n := copy(p, "a"); n < len(p); n *= 2 {
		copy(p[n:], p[:n])
	}
	b.read += int64(len(p))
	return len(p), nil
}

func sendBody(h *policyHarness, method, path, token string, body io.Reader, length int64) *httptest.ResponseRecorder {
	h.reseed()
	req := httptest.NewRequest(method, path, body)
	req.ContentLength = length
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	serve := h.router
	if arrivesInCluster(path) {
		serve = custommw.MarkInternalListener(h.router)
	}
	w := httptest.NewRecorder()
	serve.ServeHTTP(w, req)
	return w
}

func signedInToken(t *testing.T, principals []principal, name string) string {
	t.Helper()
	for _, p := range principals {
		if p.Name == name {
			return p.token
		}
	}
	t.Fatalf("no %s among the principals", name)
	return ""
}

func TestEveryRouteBoundsItsBody(t *testing.T) {
	harness, principals := policyRouter(t)
	for _, key := range mountedRoutes(t, harness.router) {
		limit, _ := allowedBody(key.Method, key.Pattern)
		if limit > 64<<20 {
			continue // TestLargeBodyRoutesKeepTheirLimit sends it a declared length
		}
		path := matrixRequestPath(key.Pattern)
		for _, p := range principals {
			body := &endlessBody{most: limit + 2<<20}
			sendBody(harness, key.Method, path, p.token, body, -1)
			// one buffer past the limit is what it takes to see that there is more
			if body.read > limit+64<<10 {
				t.Errorf("%s: read %d bytes of a body as %s, limit %d", key, body.read, p.Name, limit)
				break
			}
			if body.read > limit {
				break // read to the limit and stopped there: the other principals meet the same bound
			}
		}
	}
}

func TestATooLargeBodyIsRefusedWith413(t *testing.T) {
	harness, principals := policyRouter(t)
	token := signedInToken(t, principals, "platformAdmin")
	for _, key := range mountedRoutes(t, harness.router) {
		// A preflight is answered by CORS before anything could read it; the walk above still holds it to the limit.
		if _, large := allowedBody(key.Method, key.Pattern); large || answersOwnOrigins(key.Pattern) || key.Method == http.MethodOptions {
			continue
		}
		path := matrixRequestPath(key.Pattern)
		for _, length := range []int64{everyBodyLimit + 1, -1} {
			body := &endlessBody{most: everyBodyLimit + 1}
			w := sendBody(harness, key.Method, path, token, body, length)
			if w.Code != http.StatusRequestEntityTooLarge || !strings.Contains(w.Body.String(), strconv.Itoa(everyBodyLimit)) {
				t.Errorf("%s (declared %d): got %d %.120s, want 413 naming the limit", key, length, w.Code, w.Body.String())
			}
			if length > 0 && body.read != 0 {
				t.Errorf("%s: read %d bytes of a body whose declared length is already too large", key, body.read)
			}
		}
	}
}

func TestLargeBodyRoutesKeepTheirLimit(t *testing.T) {
	harness, principals := policyRouter(t)
	token := signedInToken(t, principals, "platformAdmin")
	used := map[string]bool{}
	for _, key := range mountedRoutes(t, harness.router) {
		limit, large := allowedBody(key.Method, key.Pattern)
		if !large {
			continue
		}
		used[key.Method+" "+key.Pattern], used[key.Pattern] = true, true
		if key.Method == http.MethodOptions {
			continue
		}
		path := matrixRequestPath(key.Pattern)
		at := sendBody(harness, key.Method, path, token, &endlessBody{most: 1 << 10}, limit)
		if at.Code == http.StatusRequestEntityTooLarge {
			t.Errorf("%s: a body of exactly %d is refused: %.160s", key, limit, at.Body.String())
		}
		if answersOwnOrigins(key.Pattern) {
			continue
		}
		over := sendBody(harness, key.Method, path, token, &endlessBody{most: 1 << 10}, limit+1)
		if over.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s: a body of %d got %d, want 413", key, limit+1, over.Code)
		}
	}
	for listed := range largeBodyRoutes {
		if !used[listed] {
			t.Errorf("%q is listed and no route is mounted there", listed)
		}
	}
}

// A body up to the limit is served as before: the routes that were unbounded take a small one and one of exactly 4 MiB.
func TestABodyWithinTheLimitIsServed(t *testing.T) {
	router, who := matrixRouter(t)
	for _, size := range []int{2, everyBodyLimit} {
		payload := append(append([]byte(`{`), bytes.Repeat([]byte(" "), size-2)...), '}')
		req := httptest.NewRequest(http.MethodPost, "/api/provision/estimate", bytes.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+who[callerDeveloper])
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Errorf("a body of %d bytes: got %d %.160s, want 200", len(payload), w.Code, w.Body.String())
		}
	}
}

// Without a sign-in a body is not read ahead of the gate that turns the caller away.
func TestABodyWithoutASignInIsNotRead(t *testing.T) {
	harness, _ := policyRouter(t)
	body := &endlessBody{most: everyBodyLimit}
	w := sendBody(harness, http.MethodPost, "/api/auth/tokens/", "", body, -1)
	if w.Code != http.StatusUnauthorized || body.read != 0 {
		t.Errorf("got %d after reading %d bytes, want 401 and nothing read", w.Code, body.read)
	}
}

// The migration routes have no limit of their own behind the list, so a body that does not declare its length
// has to get the same 413 there too.
func TestAMigrationOverItsLimitWithNoDeclaredLengthIsRefusedWith413(t *testing.T) {
	harness, principals := policyRouter(t)
	token := signedInToken(t, principals, "orgDeveloper")
	const limit = 10 << 20
	for _, tail := range []string{"", "pending"} {
		path := "/api/provision/" + matrixProjectA + "/migrations/" + tail
		w := sendBody(harness, http.MethodPost, path, token, &endlessBody{most: limit + 1}, -1)
		if w.Code != http.StatusRequestEntityTooLarge || !strings.Contains(w.Body.String(), strconv.Itoa(limit)) {
			t.Errorf("%s: got %d %.120s, want 413 naming the limit", path, w.Code, w.Body.String())
		}
	}
}

// The router answers an address with and without its last slash, and Studio sends migrations without it: both
// forms take the same body.
func TestALargeBodyRouteKeepsItsLimitWithoutTheLastSlash(t *testing.T) {
	harness, principals := policyRouter(t)
	token := signedInToken(t, principals, "platformAdmin")
	tried := 0
	for _, key := range mountedRoutes(t, harness.router) {
		limit, large := allowedBody(key.Method, key.Pattern)
		if !large || key.Method == http.MethodOptions || !strings.HasSuffix(key.Pattern, "/") {
			continue
		}
		tried++
		path := strings.TrimSuffix(matrixRequestPath(key.Pattern), "/")
		w := sendBody(harness, key.Method, path, token, &endlessBody{most: 1 << 10}, limit)
		if w.Code == http.StatusRequestEntityTooLarge {
			t.Errorf("%s %s: a body of %d is refused: %.160s", key.Method, path, limit, w.Body.String())
		}
	}
	if tried == 0 {
		t.Fatal("no route with a last slash was tried")
	}
}

// A body of exactly 4 MiB is taken on every route: whatever it answers, it is not the refusal of this limit.
func TestABodyOfExactlyTheLimitIsNotRefusedByIt(t *testing.T) {
	harness, principals := policyRouter(t)
	token := signedInToken(t, principals, "platformAdmin")
	exactly := bytes.Repeat([]byte(" "), everyBodyLimit)
	for _, key := range mountedRoutes(t, harness.router) {
		if _, large := allowedBody(key.Method, key.Pattern); large {
			continue
		}
		w := sendBody(harness, key.Method, matrixRequestPath(key.Pattern), token, bytes.NewReader(exactly), everyBodyLimit)
		if w.Code == http.StatusRequestEntityTooLarge && strings.Contains(w.Body.String(), strconv.Itoa(everyBodyLimit)) {
			t.Errorf("%s: a body of exactly the limit is refused: %.160s", key, w.Body.String())
		}
	}
}
