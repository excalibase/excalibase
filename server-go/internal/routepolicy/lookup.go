package routepolicy

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"
)

// lookupRouter matches a request to its row with chi's own matcher, so a
// path resolves to exactly the route the real router mounted it under. Each
// route's handler names its own row: chi's RoutePattern drops a trailing
// slash, so the pattern it reports cannot be used as the key.
var (
	lookupOnce   sync.Once
	lookupRouter *chi.Mux
)

type matchedKey struct{}

// Match is the row a request reaches and the path parameters chi read for it.
type Match struct {
	Row    Row
	Params map[string]string
}

// NamesOneself reports whether the request is one its row lets a member make on themself, and names the caller.
func (m Match) NamesOneself(userID string) bool {
	return userID != "" && m.Row.OwnParam != "" && m.Params[m.Row.OwnParam] == userID
}

func buildLookup() {
	index, err := Index()
	if err != nil {
		panic(err)
	}
	router := chi.NewRouter()
	for key, row := range index {
		router.Method(key.Method, key.Pattern, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if matched, ok := r.Context().Value(matchedKey{}).(*Match); ok {
				matched.Row, matched.Params = row, paramsOf(r)
			}
		}))
	}
	lookupRouter = router
}

// Lookup finds the row of the route a request reaches. Unknown routes are
// reported as such; a caller deciding access treats that as a refusal.
func Lookup(method, path string) (Row, bool) {
	match, ok := LookupMatch(method, path)
	return match.Row, ok
}

// LookupMatch is Lookup that also returns the path parameters, read by the
// same matcher that chose the row. The map is the caller's own.
func LookupMatch(method, path string) (Match, bool) {
	lookupOnce.Do(buildLookup)
	if match, ok := lookupExact(method, path); ok || strings.HasSuffix(path, "/") {
		return match, ok
	}
	// A subtree's root is served with and without its slash.
	return lookupExact(method, path+"/")
}

func lookupExact(method, path string) (Match, bool) {
	var matched Match
	ctx := context.WithValue(context.Background(), matchedKey{}, &matched)
	request := (&http.Request{Method: method, URL: &url.URL{Path: path}, Header: http.Header{}}).WithContext(ctx)
	lookupRouter.ServeHTTP(discardResponse{}, request)
	return matched, matched.Row.Pattern != ""
}

func paramsOf(r *http.Request) map[string]string {
	routeContext := chi.RouteContext(r.Context())
	params := make(map[string]string, len(routeContext.URLParams.Keys))
	for i, key := range routeContext.URLParams.Keys {
		params[key] = routeContext.URLParams.Values[i]
	}
	return params
}

// discardResponse swallows what chi writes for an unmatched route.
type discardResponse struct{}

func (discardResponse) Header() http.Header         { return http.Header{} }
func (discardResponse) Write(b []byte) (int, error) { return len(b), nil }
func (discardResponse) WriteHeader(int) {
	// A lookup reads the matched row, never the status.
}
