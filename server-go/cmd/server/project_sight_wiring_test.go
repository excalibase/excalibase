package main

import (
	"net/http"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

// Without this middleware on the real router every refusal says "a deleted project", even to its owner.
func TestTheRealRouterGivesAnswersTheCallersProjectSight(t *testing.T) {
	router, _ := matrixRouter(t)
	installed := slices.ContainsFunc(router.(chi.Routes).Middlewares(), func(mw func(http.Handler) http.Handler) bool {
		return strings.Contains(runtime.FuncForPC(reflect.ValueOf(mw).Pointer()).Name(), ".ProjectSight.")
	})
	if !installed {
		t.Fatal("ProjectSight is not on the root router")
	}
}
