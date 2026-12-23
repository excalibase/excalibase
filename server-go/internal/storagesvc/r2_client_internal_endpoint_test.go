package storagesvc

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A single host (EXC-578) reaches the store over the internal network: the
// public address is not reachable from inside the platform.
func TestR2_InternalEndpointTakesServerCalls(t *testing.T) {
	var internalCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		internalCalls++
		w.Header().Set("Content-Length", "5")
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("ETag", `"abc"`)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	c, err := NewR2Client(R2Config{
		AccessKeyID: "k", SecretAccessKey: "s", Bucket: testPlatformBucket,
		Endpoint:         "https://files.example.test:8443",
		InternalEndpoint: srv.URL,
	})
	if err != nil {
		t.Fatalf("NewR2Client: %v", err)
	}

	stat, err := c.HeadObject(context.Background(), testProjABC, "assets", "a.txt")
	if err != nil {
		t.Fatalf("HeadObject through the internal endpoint: %v", err)
	}
	if internalCalls != 1 || stat.Size != 5 {
		t.Errorf("internal calls = %d, size = %d; want 1 call reaching the internal endpoint", internalCalls, stat.Size)
	}
}
