package shadow

import (
	"maps"
	"net/http"

	"github.com/go-chi/chi/v5"
)

// job is what a request leaves behind for the check once it has been answered:
// copies only, so nothing the request's own goroutine or the router's pool
// reuses is read later. It holds no body and no header.
type job struct {
	method        string
	path          string
	rawPath       string
	credential    Credential
	status        int
	routedPattern string
	routedParams  map[string]string
	// bodyOrg is the org the handler said it resolved from the request body, when it said.
	bodyOrg string
}

// jobOf copies out what the check needs. The router's context is complete only
// now, after the handler has run: its pattern is the whole route and its
// parameters are the ones the handler read.
func jobOf(r *http.Request, status int, bodyOrg string) job {
	queued := job{
		method: r.Method, path: r.URL.Path, rawPath: r.URL.RawPath,
		credential: CredentialOf(r.Context()), status: status, bodyOrg: bodyOrg,
	}
	if routing := chi.RouteContext(r.Context()); routing != nil {
		queued.routedPattern = routing.RoutePattern()
		queued.routedParams = make(map[string]string, len(routing.URLParams.Keys))
		for i, key := range routing.URLParams.Keys {
			queued.routedParams[key] = routing.URLParams.Values[i]
		}
	}
	return queued
}

// wildcardParam is chi's name for what a mounted subtree or a trailing "*" matched.
const wildcardParam = "*"

// sameParams compares the named path parameters, which are what decide whose
// resource a request is about. The wildcard is left out: a subtree's mount adds
// one that a lone lookup route does not have.
func sameParams(lookedUp, routed map[string]string) bool {
	return maps.Equal(withoutWildcard(lookedUp), withoutWildcard(routed))
}

func withoutWildcard(params map[string]string) map[string]string {
	named := make(map[string]string, len(params))
	for key, value := range params {
		if key != wildcardParam {
			named[key] = value
		}
	}
	return named
}
