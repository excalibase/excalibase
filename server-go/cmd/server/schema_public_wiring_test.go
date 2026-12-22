package main

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/handler"
)

// EXC-1077: the production schema routes put back a dropped public schema
// before a change, and leave reads alone.
func TestSchemaChangeRoutesRestoreThePublicSchema(t *testing.T) {
	router, who, _ := buildMatrixWith(t, config.AppConfig{DeploymentMode: "selfhosted"}, func(deps *handlerDeps) {
		deps.schemaHandler = handler.NewSchemaHandler(closedPools{}, time.Second)
	})
	for _, tc := range []struct {
		method, path string
		want         bool
	}{
		{http.MethodPost, "/ddl", true},
		{http.MethodPost, "/import", true},
		{http.MethodGet, "/tables", false},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			var logged bytes.Buffer
			log.SetOutput(&logged)
			defer log.SetOutput(os.Stderr)
			req := httptest.NewRequest(tc.method, "/api/schema/"+matrixProjectA+tc.path, strings.NewReader(`{"sql":"SELECT 1"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+who[callerDeveloper])

			router.ServeHTTP(httptest.NewRecorder(), req)

			if got := strings.Contains(logged.String(), "restore the public schema"); got != tc.want {
				t.Fatalf("restore attempted = %v, want %v", got, tc.want)
			}
		})
	}
}
