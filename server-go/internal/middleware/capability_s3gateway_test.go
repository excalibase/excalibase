package middleware

import (
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/wire"
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// The S3 gateway's token reaches its own five calls and nothing else, and no
// other service token reaches them.
func TestRequiredCapability_S3GatewayCalls(t *testing.T) {
	for _, name := range []string{"authorize", "buckets", "bucket", "objects", "object"} {
		want, ok := RequiredCapability(http.MethodPost, "/internal/s3gateway/"+name)
		if !ok || want.String() != "s3gateway:serve" {
			t.Errorf("%s: %v %v", name, want, ok)
		}
	}
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/internal/s3gateway/authorize"},
		{http.MethodPost, "/internal/s3gateway/other"},
		{http.MethodPost, "/internal/s3gateway/object/x"},
		{http.MethodPost, "/internal/s3gateway"},
	} {
		if want, ok := RequiredCapability(c.method, c.path); ok {
			t.Errorf("%s %s granted %v", c.method, c.path, want)
		}
	}
}

func TestS3GatewayTokenIsAdmittedOnlyToItsCalls(t *testing.T) {
	gateway := &domain.AccessToken{Name: "svc-s3gateway", Permissions: []string{"s3gateway:serve"}}
	if code, reached := serveWithToken(t, gateway, http.MethodPost, "/internal/s3gateway/object"); code != http.StatusOK || !reached {
		t.Fatalf("its own call = %d reached=%v", code, reached)
	}
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/api/vault/secrets/pki/signing/private"},
		{http.MethodPost, "/internal/email/send"},
		{http.MethodGet, "/api/projects/proj-1/info"},
	} {
		if code, reached := serveWithToken(t, gateway, c.method, c.path); code != http.StatusForbidden || reached {
			t.Errorf("%s %s = %d reached=%v", c.method, c.path, code, reached)
		}
	}
	other := &domain.AccessToken{Name: "svc-auth", Permissions: permsAuth}
	if code, _ := serveWithToken(t, other, http.MethodPost, "/internal/s3gateway/object"); code != http.StatusForbidden {
		t.Fatalf("another service token = %d", code)
	}
}

// Every call the gateway makes, writes included, is granted the gateway's capability: the write calls (put, delete,
// multipart) once answered 403 because only the first five were listed, so a key could read and list but not store.
func TestRequiredCapability_EveryS3GatewayCallIsGranted(t *testing.T) {
	for _, name := range wire.Names {
		want, ok := RequiredCapability(http.MethodPost, wire.Path+name)
		if !ok || want.String() != "s3gateway:serve" {
			t.Errorf("%s: %v %v", name, want, ok)
		}
	}
}

// The route policy and the capability gate agree: every /internal/s3gateway route the table lists is one the gateway's
// token may call, and the table lists every call of the gateway.
func TestEveryS3GatewayPolicyRouteHasItsCapability(t *testing.T) {
	listed := map[string]bool{}
	for _, row := range routepolicy.Table() {
		if !strings.HasPrefix(row.Pattern, wire.Path) {
			continue
		}
		listed[strings.TrimPrefix(row.Pattern, wire.Path)] = true
		if want, ok := RequiredCapability(http.MethodPost, row.Pattern); !ok || want.String() != "s3gateway:serve" {
			t.Errorf("%s is in the route policy but the gateway's token is refused: %v %v", row.Pattern, want, ok)
		}
	}
	for _, name := range wire.Names {
		if !listed[name] {
			t.Errorf("the gateway calls %s and the route policy does not list it", name)
		}
	}
}

func TestTheS3GatewayTokenReachesItsPutCall(t *testing.T) {
	gateway := &domain.AccessToken{Name: "svc-s3gateway", Permissions: []string{"s3gateway:serve"}}
	if code, reached := serveWithToken(t, gateway, http.MethodPost, "/internal/s3gateway/put"); code != http.StatusOK || !reached {
		t.Fatalf("put = %d reached=%v", code, reached)
	}
}
