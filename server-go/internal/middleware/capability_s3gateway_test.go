package middleware

import (
	"net/http"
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
