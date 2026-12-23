package handler

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/s3gateway/wire"
	"github.com/excalibase/provisioning-poc/internal/s3keys"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
	"github.com/go-chi/chi/v5"
)

// recordingStore is every storage call the gateway can make; any call at all
// is a failure for a project that is not served.
type recordingStore struct {
	scriptedMultipart
	writes []string
}

func (r *recordingStore) S3BeginPut(context.Context, string, string, string, storagesvc.S3PutRequest) (*storagesvc.S3PutTicket, error) {
	r.writes = append(r.writes, "begin")
	return nil, nil
}
func (r *recordingStore) S3ConfirmPut(context.Context, string, string, string, string, storagesvc.S3PutDone) (*storagesvc.S3Object, error) {
	r.writes = append(r.writes, "confirm")
	return &storagesvc.S3Object{}, nil
}
func (r *recordingStore) S3DiscardPut(context.Context, string, string, string) error {
	r.writes = append(r.writes, "discard")
	return nil
}
func (r *recordingStore) S3Delete(context.Context, string, string, string) error {
	r.writes = append(r.writes, "delete")
	return nil
}

// A project that is not served (deleted, in its grace, restoring) answers every
// call of the gateway the same way, before storage is reached (EXC-1106).
func TestS3GatewayRoutes_AProjectThatIsNotServingIsRefusedOnEveryRoute(t *testing.T) {
	rig := newMultipartRig(t)
	store := &recordingStore{}
	rig.router = gatewayRouterFor(rig, store)
	rig.keys.failAuth(s3keys.ErrProjectNotServing)
	rig.keys.failAccess(s3keys.ErrProjectNotServing)
	routes := map[string]bool{}
	walk := func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		routes[route] = true
		return nil
	}
	router := chi.NewRouter()
	NewS3GatewayHandler(rig.keys, store).Routes(router)
	if err := chi.Walk(router, walk); err != nil {
		t.Fatal(err)
	}
	if len(routes) != 14 {
		t.Fatalf("the gateway has %d routes; give each a row here", len(routes))
	}
	for route := range routes {
		t.Run(route, func(t *testing.T) {
			status, raw := rig.call(route[len(wire.Path):], map[string]any{"accessKeyId": "EXS3KEY", "bucket": mpBucket, "key": mpKey})
			body := errorOf(t, raw)
			if status != http.StatusForbidden || body.Code != "AccessDenied" || body.Message != "the project is not available" {
				t.Fatalf("%d %s", status, raw)
			}
			if bytes.Contains(raw, []byte("proj-1")) {
				t.Fatalf("the answer names the project: %s", raw)
			}
			if len(store.writes) != 0 || len(store.projects) != 0 || len(store.created)+len(store.linked)+len(store.aborted)+len(store.listed)+len(store.completions) != 0 {
				t.Fatalf("storage was reached: %+v", store)
			}
		})
	}
}

func gatewayRouterFor(rig *multipartRig, store gatewayStorage) http.Handler {
	gateway := NewS3GatewayHandler(rig.keys, store)
	gateway.now = func() time.Time { return rig.now }
	router := chi.NewRouter()
	gateway.Routes(router)
	return router
}

func TestS3GatewayRoutes_AnUnreadableProjectIsAnOutageNotADenial(t *testing.T) {
	rig := newMultipartRig(t)
	rig.keys.failAccess(errors.New("check the project: connect 10.0.0.5:5432 failed"))
	status, raw := rig.call(wire.MultipartAbort, rig.upload(wire.OpAbortMultipart))
	if body := errorOf(t, raw); status != http.StatusServiceUnavailable || body.Code != "ServiceUnavailable" || bytes.Contains(raw, []byte("10.0.0.5")) {
		t.Fatalf("%d %s", status, raw)
	}
}
