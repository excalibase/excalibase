package s3gateway_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

func errorCode(t *testing.T, err error) string {
	t.Helper()
	var api smithy.APIError
	if !errors.As(err, &api) {
		t.Fatalf("err = %v, want an S3 API error", err)
	}
	return api.ErrorCode()
}

func (g *rig) seed() {
	g.world.put("proj-1", "photos", "hello.txt", []byte("hello, world"))
	g.world.put("proj-1", "photos", "docs/a b.txt", []byte("spaced"))
	g.world.put("proj-1", "photos", "docs/c.txt", []byte("c"))
	g.world.put("proj-1", "photos", "zeta.txt", []byte("z"))
	g.world.put("proj-1", "backups", "dump.sql", []byte("select 1"))
	g.world.put("proj-2", "secrets-of-others", "plans.txt", []byte("not yours"))
}

func TestSignedReadsWork(t *testing.T) {
	g := newRig(t)
	g.seed()
	ctx := context.Background()
	client := g.client(readKeyID, readSecret)

	buckets, err := client.ListBuckets(ctx, &s3.ListBucketsInput{})
	if err != nil || len(buckets.Buckets) != 2 || aws.ToString(buckets.Buckets[0].Name) != "photos" {
		t.Fatalf("ListBuckets = %v, %v", buckets, err)
	}
	object, err := client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("photos"), Key: aws.String("hello.txt")})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(object.Body)
	if string(body) != "hello, world" || aws.ToString(object.ETag) != `"etag-hello.txt"` {
		t.Fatalf("body %q etag %s", body, aws.ToString(object.ETag))
	}
	head, err := client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("photos"), Key: aws.String("hello.txt")})
	if err != nil || aws.ToInt64(head.ContentLength) != 12 || aws.ToString(head.ContentType) != "text/plain" {
		t.Fatalf("HeadObject = %v, %v", head, err)
	}
	if _, err := client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String("photos")}); err != nil {
		t.Fatal(err)
	}
	location, err := client.GetBucketLocation(ctx, &s3.GetBucketLocationInput{Bucket: aws.String("photos")})
	if err != nil || string(location.LocationConstraint) != "us-east-1" {
		t.Fatalf("GetBucketLocation = %v, %v", location, err)
	}
}

func TestRangeReadsAreAnsweredPartially(t *testing.T) {
	g := newRig(t)
	g.seed()
	object, err := g.client(readKeyID, readSecret).GetObject(context.Background(),
		&s3.GetObjectInput{Bucket: aws.String("photos"), Key: aws.String("hello.txt"), Range: aws.String("bytes=7-11")})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(object.Body)
	if string(body) != "world" || aws.ToString(object.ContentRange) != "bytes 7-11/12" {
		t.Fatalf("body %q range %s", body, aws.ToString(object.ContentRange))
	}
}

func TestListObjectsV2PagesAndRollsUpWithURLEncodedKeys(t *testing.T) {
	g := newRig(t)
	g.seed()
	client := g.client(readKeyID, readSecret)
	var keys []string
	pages := s3.NewListObjectsV2Paginator(client, &s3.ListObjectsV2Input{Bucket: aws.String("photos"), MaxKeys: aws.Int32(2)})
	for pages.HasMorePages() {
		page, err := pages.NextPage(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range page.Contents {
			keys = append(keys, aws.ToString(o.Key))
		}
	}
	if strings.Join(keys, "|") != "docs/a b.txt|docs/c.txt|hello.txt|zeta.txt" {
		t.Fatalf("keys = %v", keys)
	}
	rolled, err := client.ListObjectsV2(context.Background(), &s3.ListObjectsV2Input{Bucket: aws.String("photos"), Delimiter: aws.String("/")})
	if err != nil || len(rolled.CommonPrefixes) != 1 || aws.ToString(rolled.CommonPrefixes[0].Prefix) != "docs/" || aws.ToInt32(rolled.KeyCount) != 3 {
		t.Fatalf("rolled = %v, %v", rolled, err)
	}
}

func TestMissingThingsAnswerInS3Terms(t *testing.T) {
	g := newRig(t)
	g.seed()
	client := g.client(readKeyID, readSecret)
	_, err := client.GetObject(context.Background(), &s3.GetObjectInput{Bucket: aws.String("photos"), Key: aws.String("nope.txt")})
	if code := errorCode(t, err); code != "NoSuchKey" {
		t.Fatalf("code = %s", code)
	}
	_, err = client.ListObjectsV2(context.Background(), &s3.ListObjectsV2Input{Bucket: aws.String("no-such-bucket")})
	if code := errorCode(t, err); code != "NoSuchBucket" {
		t.Fatalf("code = %s", code)
	}
}

func TestErrorsAreS3XML(t *testing.T) {
	g := newRig(t)
	resp, err := http.Get(g.gateway.URL + "/photos/hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get("Content-Type") != "application/xml" ||
		!strings.Contains(string(raw), "<Error><Code>AccessDenied</Code>") || !strings.Contains(string(raw), "<RequestId>") ||
		resp.Header.Get("X-Amz-Request-Id") == "" || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("%d %v %s", resp.StatusCode, resp.Header, raw)
	}
}

func TestRefusedKeysAndSignatures(t *testing.T) {
	g := newRig(t)
	g.seed()
	ctx := context.Background()
	get := func(client *s3.Client) error {
		_, err := client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("photos"), Key: aws.String("hello.txt")})
		return err
	}
	if err := get(g.client(readKeyID, "not-the-secret")); errorCode(t, err) != "AccessDenied" {
		t.Errorf("wrong secret: %v", err)
	}
	if err := get(g.client("EXS3NOSUCHKEY0000000", readSecret)); errorCode(t, err) != "AccessDenied" {
		t.Errorf("unknown key: %v", err)
	}
	signed := g.client(readKeyID, readSecret)
	*g.clock = g.clock.Add(time.Hour)
	if err := get(signed); errorCode(t, err) != "RequestTimeTooSkewed" {
		t.Errorf("a request an hour old: %v", err)
	}
	*g.clock = time.Now()
	if err := get(signed); err != nil {
		t.Fatalf("the key works until revoked: %v", err)
	}
	g.world.revoke(readKeyID)
	if err := get(signed); errorCode(t, err) != "AccessDenied" {
		t.Errorf("a revoked key: %v", err)
	}
}

func TestAnotherProjectsBucketsAreUnreachable(t *testing.T) {
	g := newRig(t)
	g.seed()
	ctx := context.Background()
	client := g.client(readKeyID, readSecret)
	_, err := client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("secrets-of-others"), Key: aws.String("plans.txt")})
	if errorCode(t, err) != "NoSuchBucket" {
		t.Errorf("get: %v", err)
	}
	_, err = client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String("secrets-of-others")})
	if errorCode(t, err) != "NoSuchBucket" {
		t.Errorf("list: %v", err)
	}
	buckets, _ := client.ListBuckets(ctx, &s3.ListBucketsInput{})
	for _, b := range buckets.Buckets {
		if aws.ToString(b.Name) == "secrets-of-others" {
			t.Errorf("another project's bucket is listed")
		}
	}
	for _, project := range g.world.storageCalls() {
		if project != "proj-1" {
			t.Fatalf("storage was asked about project %s on behalf of a proj-1 key", project)
		}
	}
}

func TestAKeyScopedToNamedBucketsReachesOnlyThose(t *testing.T) {
	g := newRig(t)
	g.seed()
	client := g.client(rwdKeyID, rwdSecret)
	if _, err := client.HeadBucket(context.Background(), &s3.HeadBucketInput{Bucket: aws.String("backups")}); err == nil {
		t.Fatal("a key scoped to photos read backups")
	}
	buckets, err := client.ListBuckets(context.Background(), &s3.ListBucketsInput{})
	if err != nil || len(buckets.Buckets) != 1 || aws.ToString(buckets.Buckets[0].Name) != "photos" {
		t.Fatalf("buckets = %v, %v", buckets, err)
	}
}

func TestWritesAndDeletesAreRefusedWhenTheKeyLacksTheFlag(t *testing.T) {
	g := newRig(t)
	g.seed()
	ctx := context.Background()
	readOnly := g.client(readKeyID, readSecret)
	_, err := readOnly.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("photos"), Key: aws.String("x.txt"), Body: strings.NewReader("x")})
	if errorCode(t, err) != "AccessDenied" {
		t.Errorf("read-only key writing: %v", err)
	}
	noDelete := g.client(rwdKeyID, rwdSecret)
	_, err = noDelete.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String("photos"), Key: aws.String("hello.txt")})
	if errorCode(t, err) != "AccessDenied" {
		t.Errorf("a key without delete deleting: %v", err)
	}
	_, err = noDelete.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: aws.String("photos"),
		Delete: &types.Delete{Objects: []types.ObjectIdentifier{{Key: aws.String("hello.txt")}}}})
	if errorCode(t, err) != "AccessDenied" {
		t.Errorf("a key without delete deleting many: %v", err)
	}
}

func TestOperationsOutsideTheListAnswerNotImplemented(t *testing.T) {
	g := newRig(t)
	g.seed()
	_, err := g.client(readKeyID, readSecret).GetObjectAcl(context.Background(), &s3.GetObjectAclInput{Bucket: aws.String("photos"), Key: aws.String("hello.txt")})
	if code := errorCode(t, err); code != "NotImplemented" {
		t.Fatalf("code = %s", code)
	}
}

func TestPresignedAndAnonymousRequestsAreRefused(t *testing.T) {
	g := newRig(t)
	g.seed()
	presigned, err := s3.NewPresignClient(g.client(readKeyID, readSecret)).PresignGetObject(context.Background(),
		&s3.GetObjectInput{Bucket: aws.String("photos"), Key: aws.String("hello.txt")})
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{presigned.URL, g.gateway.URL + "/photos/hello.txt"} {
		resp, err := http.Get(target)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s answered %d", target, resp.StatusCode)
		}
	}
}

func TestLargeObjectsStreamWithoutBeingBuffered(t *testing.T) {
	released := make(chan struct{})
	g := newRig(t)
	g.world.put("proj-1", "photos", "big.bin", nil)
	g.store.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "2097152")
		first := bytes.Repeat([]byte{'a'}, 1<<20)
		_, _ = w.Write(first)
		w.(http.Flusher).Flush()
		select {
		case <-released:
		case <-time.After(20 * time.Second):
			return
		}
		_, _ = w.Write(bytes.Repeat([]byte{'b'}, 1<<20))
	})
	object, err := g.client(readKeyID, readSecret).GetObject(context.Background(), &s3.GetObjectInput{Bucket: aws.String("photos"), Key: aws.String("big.bin")})
	if err != nil {
		t.Fatal(err)
	}
	head := make([]byte, 1<<20)
	done := make(chan error, 1)
	go func() { _, err := io.ReadFull(object.Body, head); done <- err }()
	select {
	case err := <-done:
		if err != nil || head[0] != 'a' {
			t.Fatalf("first megabyte: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the first megabyte did not arrive while the store was still sending: the object is being buffered")
	}
	close(released)
	rest, err := io.ReadAll(object.Body)
	if err != nil || len(rest) != 1<<20 {
		t.Fatalf("rest = %d, %v", len(rest), err)
	}
}
