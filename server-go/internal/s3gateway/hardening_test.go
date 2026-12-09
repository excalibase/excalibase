package s3gateway_test

import (
	"bytes"
	"context"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/excalibase/provisioning-poc/internal/s3gateway"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/wire"
)

func TestAStolenServiceTokenAndAKeyIdReadNothing(t *testing.T) {
	g := newRig(t)
	g.seed()
	for name, body := range map[string]string{
		wire.Object:  `{"accessKeyId":"` + readKeyID + `","bucket":"photos","key":"hello.txt","withUrl":true}`,
		wire.Objects: `{"accessKeyId":"` + readKeyID + `","bucket":"photos"}`,
		wire.Buckets: `{"accessKeyId":"` + readKeyID + `"}`,
		wire.Bucket:  `{"accessKeyId":"` + readKeyID + `","bucket":"photos","op":"HeadBucket"}`,
	} {
		req, _ := http.NewRequest(http.MethodPost, g.control.URL+wire.Path+name, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden || strings.Contains(string(raw), g.store.URL) {
			t.Errorf("%s with only the token: %d %s", name, resp.StatusCode, raw)
		}
	}
}

func (g *rig) statusFrom(t *testing.T, network, keyID, secret string) int {
	t.Helper()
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

func TestTwoHundredBadSignaturesNamingAKeyFromManyNetworksDoNotStopItsOwner(t *testing.T) {
	g := newRig(t, trustLoopback())
	g.seed()
	for i := 0; i < 200; i++ {
		network := "10." + string(rune('0'+i/100)) + "." + string(rune('0'+i/10%10)) + "." + string(rune('0'+i%10))
		if got := g.statusFrom(t, network, readKeyID, "wrong"); got == http.StatusOK {
			t.Fatalf("a bad signature was accepted from %s", network)
		}
	}
	for i := 0; i < 3; i++ {
		if got := g.statusFrom(t, "198.51.100.9", readKeyID, readSecret); got != http.StatusOK {
			t.Fatalf("the owner's valid request %d answered %d after the flood", i, got)
		}
	}
}

func holdOneStream(release <-chan struct{}) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-release
	}
}

func TestOneKeyCannotTakeEverySlot(t *testing.T) {
	g := newRig(t, func(cfg *s3gateway.Config) { cfg.InFlight, cfg.PerKeyInFlight = 10, 1 })
	g.seed()
	release := make(chan struct{})
	g.store.Config.Handler = holdOneStream(release)
	first, err := g.client(readKeyID, readSecret).GetObject(context.Background(), &s3.GetObjectInput{Bucket: aws.String("photos"), Key: aws.String("hello.txt")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { close(release); _ = first.Body.Close() }()
	_, err = g.client(readKeyID, readSecret).HeadBucket(context.Background(), &s3.HeadBucketInput{Bucket: aws.String("photos")})
	if err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("a second request on a key at its cap: %v", err)
	}
	if _, err = g.client(rwdKeyID, rwdSecret).HeadBucket(context.Background(), &s3.HeadBucketInput{Bucket: aws.String("photos")}); err != nil {
		t.Fatalf("another key was refused while the first was at its cap: %v", err)
	}
}

func TestAReaderThatStopsReadingIsCutAndItsSlotFreed(t *testing.T) {
	g := newRig(t, func(cfg *s3gateway.Config) { cfg.InFlight, cfg.WriteStall = 1, 200*time.Millisecond })
	g.seed()
	chunk := bytes.Repeat([]byte{'x'}, 1<<20)
	g.store.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "134217728")
		for i := 0; i < 128; i++ {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	})
	stalled, err := g.client(readKeyID, readSecret).GetObject(context.Background(), &s3.GetObjectInput{Bucket: aws.String("photos"), Key: aws.String("hello.txt")})
	if err != nil {
		t.Fatal(err)
	}
	defer stalled.Body.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, err := g.client(readKeyID, readSecret).HeadBucket(context.Background(), &s3.HeadBucketInput{Bucket: aws.String("photos")})
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the stalled transfer still holds the slot: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestMaxKeysZeroIsAnEmptyUntruncatedPage(t *testing.T) {
	g := newRig(t)
	g.seed()
	page, err := g.client(readKeyID, readSecret).ListObjectsV2(context.Background(), &s3.ListObjectsV2Input{Bucket: aws.String("photos"), MaxKeys: aws.Int32(0)})
	if err != nil || len(page.Contents) != 0 || aws.ToBool(page.IsTruncated) || aws.ToInt32(page.KeyCount) != 0 {
		t.Fatalf("max-keys=0 listed %v, truncated=%v: %v", page.Contents, aws.ToBool(page.IsTruncated), err)
	}
	if _, err := g.client(readKeyID, readSecret).ListObjectsV2(context.Background(), &s3.ListObjectsV2Input{Bucket: aws.String("backups"), MaxKeys: aws.Int32(0)}); err != nil {
		t.Fatalf("the key's own bucket: %v", err)
	}
	if _, err := g.client(rwdKeyID, rwdSecret).ListObjectsV2(context.Background(), &s3.ListObjectsV2Input{Bucket: aws.String("backups"), MaxKeys: aws.Int32(0)}); err == nil {
		t.Fatal("max-keys=0 skipped the bucket check")
	}
}

func TestAPlusInThePrefixIsAPlusNotASpace(t *testing.T) {
	g := newRig(t)
	g.world.put("proj-1", "photos", "a+b/one.txt", []byte("1"))
	g.world.put("proj-1", "photos", "a b/two.txt", []byte("2"))
	signed, _ := url.Parse(g.gateway.URL + "/photos?list-type=2&prefix=a%2Bb")
	req, _ := http.NewRequest(http.MethodGet, signed.String(), nil)
	req.Header.Set("X-Amz-Content-Sha256", emptyHash)
	creds := aws.Credentials{AccessKeyID: readKeyID, SecretAccessKey: readSecret}
	if err := v4.NewSigner(s3Signing).SignHTTP(context.Background(), creds, req, emptyHash, "s3", "us-east-1", *g.clock); err != nil {
		t.Fatal(err)
	}
	req.URL.RawQuery = "list-type=2&prefix=a+b"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	body := string(raw)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "a+b/one.txt") || strings.Contains(body, "a b/two.txt") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}

func TestAPresignedLinkNeverReachesTheLog(t *testing.T) {
	g := newRig(t)
	g.seed()
	g.world.linkSuffix = "?X-Amz-Signature=plainly-fake-signature"
	g.store.Close()
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(io.Discard)
	_, err := g.client(readKeyID, readSecret).GetObject(context.Background(), &s3.GetObjectInput{Bucket: aws.String("photos"), Key: aws.String("hello.txt")})
	if err == nil || !strings.Contains(logged.String(), "object store") {
		t.Fatalf("no log line about the store: %v %q", err, logged.String())
	}
	if strings.Contains(logged.String(), "plainly-fake-signature") || strings.Contains(logged.String(), "X-Amz-Signature") {
		t.Fatalf("the log carries the link: %s", logged.String())
	}
}
