package s3gateway_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/excalibase/provisioning-poc/internal/s3gateway"
)

func s3Signing(o *v4.SignerOptions) { o.DisableURIPathEscaping = true }

const emptyHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// signedRaw sends a request exactly as given, signed by a real SDK signer, so
// a path the SDK's own client would tidy up reaches the gateway untouched.
func (g *rig) signedRaw(t *testing.T, method, host, rawPath, keyID, secret string) (int, string) {
	t.Helper()
	target, err := url.Parse(g.gateway.URL + rawPath)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(method, target.String(), nil)
	req.URL.RawPath = target.EscapedPath()
	if host != "" {
		req.Host = host
	}
	req.Header.Set("X-Amz-Content-Sha256", emptyHash)
	creds := aws.Credentials{AccessKeyID: keyID, SecretAccessKey: secret}
	if err := v4.NewSigner(s3Signing).SignHTTP(context.Background(), creds, req, emptyHash, "s3", "us-east-1", *g.clock); err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

func TestPathTricksCannotEscapeTheBucket(t *testing.T) {
	g := newRig(t)
	g.seed()
	for _, path := range []string{
		"/photos/../secrets-of-others/plans.txt",
		"/photos/%2e%2e/secrets-of-others/plans.txt",
		"/photos%2F..%2Fsecrets-of-others/plans.txt",
		"/photos/./hello.txt",
		"/photos//hello.txt",
		"/photos/docs/../../secrets-of-others/plans.txt",
		"/PHOTOS/hello.txt",
		"/photos\\..\\secrets-of-others/plans.txt",
	} {
		status, body := g.signedRaw(t, http.MethodGet, "", path, readKeyID, readSecret)
		if (status != http.StatusBadRequest && status != http.StatusForbidden) || strings.Contains(body, "not yours") {
			t.Errorf("%s answered %d %s", path, status, body)
		}
	}
	for _, project := range g.world.storageCalls() {
		if project != "proj-1" {
			t.Fatalf("a path trick reached project %s", project)
		}
	}
}

func TestAnEncodedSlashInAKeyIsOneLiteralKeyNeverAnotherBucket(t *testing.T) {
	g := newRig(t)
	g.seed()
	status, _ := g.signedRaw(t, http.MethodGet, "", "/photos/docs%2Fc.txt", readKeyID, readSecret)
	if status != http.StatusOK && status != http.StatusForbidden {
		t.Fatalf("an encoded slash is either refused as unsigned or the key a/b: %d", status)
	}
	status, body := g.signedRaw(t, http.MethodGet, "", "/photos/hello.txt%2F..%2F..%2Fsecrets-of-others", readKeyID, readSecret)
	if (status != http.StatusBadRequest && status != http.StatusForbidden) || strings.Contains(body, "not yours") {
		t.Fatalf("%d %s", status, body)
	}
}

func TestVirtualHostStyleIsRefusedAndPathStyleIsNot(t *testing.T) {
	g := newRig(t)
	g.seed()
	status, body := g.signedRaw(t, http.MethodGet, "photos.s3.example.test", "/hello.txt", readKeyID, readSecret)
	if status != http.StatusBadRequest || !strings.Contains(body, "InvalidRequest") {
		t.Fatalf("virtual host: %d %s", status, body)
	}
	if status, body := g.signedRaw(t, http.MethodGet, "s3.example.test", "/photos/hello.txt", readKeyID, readSecret); status != http.StatusOK {
		t.Fatalf("path style on the public host: %d %s", status, body)
	}
}

func TestBadSignaturesFromOneNetworkAreSlowedButGoodOnesNeverSpend(t *testing.T) {
	g := newRig(t)
	g.seed()
	good := g.client(readKeyID, readSecret)
	for i := 0; i < 30; i++ {
		if _, err := good.HeadBucket(context.Background(), &s3.HeadBucketInput{Bucket: aws.String("photos")}); err != nil {
			t.Fatalf("good request %d: %v", i, err)
		}
	}
	// A listing carries an error body, so only the guard's SlowDown counts here, never a passing 503.
	bad := g.client(readKeyID, "wrong")
	slowed := false
	for i := 0; i < 20 && !slowed; i++ {
		_, err := bad.ListObjectsV2(context.Background(), &s3.ListObjectsV2Input{Bucket: aws.String("photos")})
		slowed = err != nil && strings.Contains(err.Error(), "SlowDown")
	}
	if !slowed {
		t.Fatal("twenty bad signatures in a row were never slowed")
	}
	_, err := good.ListObjectsV2(context.Background(), &s3.ListObjectsV2Input{Bucket: aws.String("photos")})
	if err == nil || !strings.Contains(err.Error(), "SlowDown") {
		t.Fatalf("the same network is slowed down, good signature or not, until the window ends: %v", err)
	}
}

func TestBadSignaturesNamingOneKeyAreSlowedFromAnyNetwork(t *testing.T) {
	g := newRig(t, trustLoopback())
	g.seed()
	statusFrom := func(network, keyID, secret string) int {
		req, _ := http.NewRequest(http.MethodGet, g.gateway.URL+"/photos/hello.txt", nil)
		req.Header.Set("X-Forwarded-For", network)
		req.Header.Set("X-Amz-Content-Sha256", emptyHash)
		creds := aws.Credentials{AccessKeyID: keyID, SecretAccessKey: secret}
		_ = v4.NewSigner(s3Signing).SignHTTP(context.Background(), creds, req, emptyHash, "s3", "us-east-1", *g.clock)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	slowed := false
	for i := 0; i < 12 && !slowed; i++ {
		slowed = statusFrom("203.0.113."+string(rune('1'+i)), readKeyID, "wrong") == http.StatusServiceUnavailable
	}
	if !slowed {
		t.Fatal("a key under attack from many networks was never slowed")
	}
	if got := statusFrom("198.51.100.9", rwdKeyID, rwdSecret); got != http.StatusOK && got != http.StatusNotFound {
		t.Fatalf("another key from a fresh network answered %d", got)
	}
}

func TestAControlPlaneOutageIsUnavailableNotDeniedAndLeaksNothing(t *testing.T) {
	g := newRig(t)
	control, _ := s3gateway.NewHTTPControl("http://127.0.0.1:1", func() (string, error) { return "secret-token", nil })
	down := httptest.NewServer(s3gateway.New(s3gateway.Config{Control: control, Failures: g.failures, Store: g.store.Client()}))
	defer down.Close()
	client := s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(down.URL), UsePathStyle: true,
		Credentials: awscredsFor(readKeyID, readSecret), RetryMaxAttempts: 1})
	_, err := client.ListBuckets(context.Background(), &s3.ListBucketsInput{})
	if code := errorCode(t, err); code != "ServiceUnavailable" || strings.Contains(err.Error(), "127.0.0.1") || strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("outage answered %v", err)
	}
}

func TestTooManyRequestsAtOnceAreTurnedAwayNotQueued(t *testing.T) {
	g := newRig(t, func(cfg *s3gateway.Config) { cfg.InFlight = 1 })
	g.seed()
	release := make(chan struct{})
	g.store.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-release
	})
	first, err := g.client(readKeyID, readSecret).GetObject(context.Background(), &s3.GetObjectInput{Bucket: aws.String("photos"), Key: aws.String("hello.txt")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { close(release); _ = first.Body.Close() }()
	_, err = g.client(readKeyID, readSecret).HeadBucket(context.Background(), &s3.HeadBucketInput{Bucket: aws.String("photos")})
	if err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("the second request while the first streams: %v", err)
	}
	time.Sleep(10 * time.Millisecond)
}
