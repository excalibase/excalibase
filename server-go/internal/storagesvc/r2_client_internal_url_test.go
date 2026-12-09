package storagesvc

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"
)

// The S3 gateway reads over the platform's network, so its link is signed for
// the internal endpoint while links for browsers stay on the public one.
func TestR2_InternalSignedGetURLIsSignedForTheInternalEndpoint(t *testing.T) {
	c, err := NewR2Client(R2Config{
		AccessKeyID: "k", SecretAccessKey: "s", Bucket: testPlatformBucket,
		Endpoint: "https://files.example.test:8443", InternalEndpoint: "http://store.internal:9000",
	})
	if err != nil {
		t.Fatal(err)
	}
	link, err := c.InternalSignedGetURL(context.Background(), testProjABC, "bkt-1", "a/b.txt", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(link)
	if err != nil || parsed.Host != "store.internal:9000" || parsed.Scheme != "http" {
		t.Fatalf("link %q is not for the internal endpoint", link)
	}
	if !strings.Contains(parsed.Path, "/projects/"+testProjABC+"/buckets/bkt-1/a/b.txt") || parsed.Query().Get("X-Amz-Expires") != "60" {
		t.Fatalf("link %q does not name the bucket's key for a minute", link)
	}
	if _, err := c.InternalSignedGetURL(context.Background(), testProjABC, "bkt-1", "../x", time.Minute); err == nil {
		t.Fatal("a traversing key must not be signed")
	}
}
