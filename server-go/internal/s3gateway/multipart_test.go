package s3gateway_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/excalibase/provisioning-poc/internal/s3gateway"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/wire"
)

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

// startUpload opens an upload and uploads the given parts, returning the id
// and the completed-part list.
func startUpload(t *testing.T, client *s3.Client, bucket, name string, parts ...[]byte) (string, []types.CompletedPart) {
	t.Helper()
	ctx := context.Background()
	created, err := client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: aws.String(bucket), Key: aws.String(name), ContentType: aws.String("application/octet-stream")})
	if err != nil || aws.ToString(created.UploadId) == "" {
		t.Fatalf("CreateMultipartUpload = %v, %v", created, err)
	}
	var done []types.CompletedPart
	for i, body := range parts {
		out, err := client.UploadPart(ctx, &s3.UploadPartInput{Bucket: aws.String(bucket), Key: aws.String(name), UploadId: created.UploadId, PartNumber: aws.Int32(int32(i + 1)), Body: bytes.NewReader(body)})
		if err != nil || aws.ToString(out.ETag) == "" {
			t.Fatalf("UploadPart %d = %v, %v", i+1, out, err)
		}
		done = append(done, types.CompletedPart{PartNumber: aws.Int32(int32(i + 1)), ETag: out.ETag})
	}
	return aws.ToString(created.UploadId), done
}

func TestMultipartOfThreePartsRoundTripsByteForByte(t *testing.T) {
	g := newRig(t)
	g.seed()
	ctx := context.Background()
	client := g.client(rwdKeyID, rwdSecret)
	parts := [][]byte{randomBytes(1<<20 + 5), randomBytes(1 << 20), randomBytes(77)}
	id, done := startUpload(t, client, "photos", "big/multi.bin", parts...)
	listed, err := client.ListParts(ctx, &s3.ListPartsInput{Bucket: aws.String("photos"), Key: aws.String("big/multi.bin"), UploadId: aws.String(id)})
	if err != nil || len(listed.Parts) != 3 || aws.ToInt64(listed.Parts[0].Size) != int64(len(parts[0])) {
		t.Fatalf("ListParts = %v, %v", listed, err)
	}
	if _, err := client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: aws.String("photos"), Key: aws.String("big/multi.bin"), UploadId: aws.String(id), MultipartUpload: &types.CompletedMultipartUpload{Parts: done}}); err != nil {
		t.Fatal(err)
	}
	object, err := client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("photos"), Key: aws.String("big/multi.bin")})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(object.Body)
	if sha256.Sum256(got) != sha256.Sum256(bytes.Join(parts, nil)) {
		t.Fatalf("read back %d bytes that differ from the parts", len(got))
	}
}

func TestListPartsPagesByMarker(t *testing.T) {
	g := newRig(t)
	client := g.client(rwdKeyID, rwdSecret)
	id, _ := startUpload(t, client, "photos", "paged.bin", []byte("a"), []byte("bb"), []byte("ccc"))
	first, err := client.ListParts(context.Background(), &s3.ListPartsInput{Bucket: aws.String("photos"), Key: aws.String("paged.bin"), UploadId: aws.String(id), MaxParts: aws.Int32(2)})
	if err != nil || len(first.Parts) != 2 || !aws.ToBool(first.IsTruncated) || aws.ToString(first.NextPartNumberMarker) != "2" {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	rest, err := client.ListParts(context.Background(), &s3.ListPartsInput{Bucket: aws.String("photos"), Key: aws.String("paged.bin"), UploadId: aws.String(id), PartNumberMarker: first.NextPartNumberMarker})
	if err != nil || len(rest.Parts) != 1 || aws.ToInt32(rest.Parts[0].PartNumber) != 3 {
		t.Fatalf("second page = %+v, %v", rest, err)
	}
}

func TestAbortEndsTheUploadAndRecordsNothing(t *testing.T) {
	g := newRig(t)
	ctx := context.Background()
	client := g.client(rwdKeyID, rwdSecret)
	id, done := startUpload(t, client, "photos", "aborted.bin", []byte("part one"))
	if _, err := client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: aws.String("photos"), Key: aws.String("aborted.bin"), UploadId: aws.String(id)}); err != nil {
		t.Fatal(err)
	}
	if g.world.openUploads() != 0 {
		t.Fatalf("%d uploads still open", g.world.openUploads())
	}
	_, err := client.UploadPart(ctx, &s3.UploadPartInput{Bucket: aws.String("photos"), Key: aws.String("aborted.bin"), UploadId: aws.String(id), PartNumber: aws.Int32(2), Body: strings.NewReader("late")})
	if errorCode(t, err) != "NoSuchUpload" {
		t.Errorf("a part after abort: %v", err)
	}
	_, err = client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: aws.String("photos"), Key: aws.String("aborted.bin"), UploadId: aws.String(id), MultipartUpload: &types.CompletedMultipartUpload{Parts: done}})
	if errorCode(t, err) != "NoSuchUpload" || stored(t, g, "proj-1", "photos", "aborted.bin") != nil {
		t.Errorf("completing after abort: %v", err)
	}
}

func TestMultipartRefusalsOpenNothing(t *testing.T) {
	g := newRig(t)
	g.seed()
	ctx := context.Background()
	create := func(client *s3.Client, bucket string) error {
		_, err := client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: aws.String(bucket), Key: aws.String("x.bin")})
		return err
	}
	for name, c := range map[string]struct {
		err  error
		code string
	}{
		"a read-only key":              {create(g.client(readKeyID, readSecret), "photos"), "AccessDenied"},
		"a key not listing the bucket": {create(g.client(rwdKeyID, rwdSecret), "backups"), "AccessDenied"},
		"another project's bucket":     {create(g.client(otherKeyID, otherSec), "photos"), "NoSuchBucket"},
	} {
		if code := errorCode(t, c.err); code != c.code {
			t.Errorf("%s: %s, want %s", name, code, c.code)
		}
	}
	if g.world.openUploads() != 0 {
		t.Fatalf("a refused create opened %d uploads", g.world.openUploads())
	}
}

func TestAnUploadIdOpensOnlyForItsOwnKeyAndObject(t *testing.T) {
	g := newRig(t)
	g.seed()
	ctx := context.Background()
	owner := g.client(rwdKeyID, rwdSecret)
	id, done := startUpload(t, owner, "photos", "mine.bin", []byte("mine"))
	other := g.client(allKeyID, allSecret)
	_, err := other.UploadPart(ctx, &s3.UploadPartInput{Bucket: aws.String("photos"), Key: aws.String("mine.bin"), UploadId: aws.String(id), PartNumber: aws.Int32(2), Body: strings.NewReader("hijack")})
	if errorCode(t, err) != "AccessDenied" {
		t.Errorf("another key's part: %v", err)
	}
	_, err = owner.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: aws.String("photos"), Key: aws.String("elsewhere.bin"), UploadId: aws.String(id), MultipartUpload: &types.CompletedMultipartUpload{Parts: done}})
	if errorCode(t, err) != "AccessDenied" {
		t.Errorf("completing onto another key: %v", err)
	}
	if stored(t, g, "proj-1", "photos", "elsewhere.bin") != nil || stored(t, g, "proj-1", "photos", "mine.bin") != nil {
		t.Fatal("a refused completion recorded an object")
	}
}

func TestACompletionNamingAPartTheStoreDoesNotHoldRecordsNothing(t *testing.T) {
	g := newRig(t)
	client := g.client(rwdKeyID, rwdSecret)
	id, _ := startUpload(t, client, "photos", "bad.bin", []byte("real"))
	_, err := client.CompleteMultipartUpload(context.Background(), &s3.CompleteMultipartUploadInput{Bucket: aws.String("photos"), Key: aws.String("bad.bin"), UploadId: aws.String(id),
		MultipartUpload: &types.CompletedMultipartUpload{Parts: []types.CompletedPart{{PartNumber: aws.Int32(1), ETag: aws.String(`"deadbeef"`)}}}})
	if err == nil || stored(t, g, "proj-1", "photos", "bad.bin") != nil {
		t.Fatalf("err = %v", err)
	}
}

func TestAPartWhoseBodyIsNotWhatWasSignedIsNotStored(t *testing.T) {
	g := newRig(t)
	client := g.client(rwdKeyID, rwdSecret)
	created, err := client.CreateMultipartUpload(context.Background(), &s3.CreateMultipartUploadInput{Bucket: aws.String("photos"), Key: aws.String("p.bin")})
	if err != nil {
		t.Fatal(err)
	}
	path := "/photos/p.bin?partNumber=1&uploadId=" + aws.ToString(created.UploadId)
	status, raw := g.do(t, http.MethodPut, rawPut{path: path, keyID: rwdKeyID, secret: rwdSecret, payloadHash: sha256Hex([]byte("AAAA")), body: strings.NewReader("BBBB"), length: 4})
	if status != http.StatusBadRequest || !strings.Contains(raw, "XAmzContentSHA256Mismatch") {
		t.Fatalf("forged part: %d %s", status, raw)
	}
	listed, err := client.ListParts(context.Background(), &s3.ListPartsInput{Bucket: aws.String("photos"), Key: aws.String("p.bin"), UploadId: created.UploadId})
	if err != nil || len(listed.Parts) != 0 {
		t.Fatalf("parts after a refused one: %v, %v", listed, err)
	}
	status, raw = g.do(t, http.MethodPut, rawPut{path: "/photos/p.bin?partNumber=10001&uploadId=" + aws.ToString(created.UploadId), keyID: rwdKeyID, secret: rwdSecret, payloadHash: unsignedPayload, body: strings.NewReader("x"), length: 1})
	if status != http.StatusBadRequest || !strings.Contains(raw, "InvalidArgument") {
		t.Fatalf("part 10001: %d %s", status, raw)
	}
}

func TestAnOversizedPartIsRefusedBeforeAnyByteIsStaged(t *testing.T) {
	g := newRig(t)
	g.world.maxObject = 10
	client := g.client(rwdKeyID, rwdSecret)
	created, _ := client.CreateMultipartUpload(context.Background(), &s3.CreateMultipartUploadInput{Bucket: aws.String("photos"), Key: aws.String("big.bin")})
	_, err := client.UploadPart(context.Background(), &s3.UploadPartInput{Bucket: aws.String("photos"), Key: aws.String("big.bin"), UploadId: created.UploadId, PartNumber: aws.Int32(1), Body: bytes.NewReader(make([]byte, 11))})
	if errorCode(t, err) != "EntityTooLarge" {
		t.Fatalf("err = %v", err)
	}
}

func TestAStolenServiceTokenAloneTouchesNoUpload(t *testing.T) {
	g := newRig(t)
	g.seed()
	client := g.client(rwdKeyID, rwdSecret)
	id, _ := startUpload(t, client, "photos", "held.bin", []byte("part"))
	base := `"accessKeyId":"` + rwdKeyID + `","grant":"","bucket":"photos","key":"held.bin","uploadId":"` + id + `"`
	for name, body := range map[string]string{
		wire.MultipartCreate:   `{"accessKeyId":"` + rwdKeyID + `","grant":"","bucket":"photos","key":"n.bin"}`,
		wire.MultipartPart:     `{` + base + `,"partNumber":2,"size":3}`,
		wire.MultipartComplete: `{` + base + `,"parts":[{"number":1,"etag":"x"}]}`,
		wire.MultipartAbort:    `{` + base + `}`,
		wire.MultipartParts:    `{` + base + `}`,
	} {
		if status := g.controlStatus(t, name, body); status != http.StatusForbidden {
			t.Errorf("%s with only the token: %d", name, status)
		}
	}
	if g.world.openUploads() != 1 {
		t.Fatalf("%d uploads open, want the one", g.world.openUploads())
	}
}

func TestAKeyThatLostItsWriteFlagCannotStartOrContinueAnUpload(t *testing.T) {
	g := newRig(t)
	grant := g.authorizeGrantWith(t, allKeyID, allSecret, http.MethodPost, "/photos/late.bin", "uploads=")
	g.world.keys[allKeyID].key.Permissions.Write = false
	body := `{"accessKeyId":"` + allKeyID + `","grant":"` + grant + `","bucket":"photos","key":"late.bin"}`
	if status := g.controlStatus(t, wire.MultipartCreate, body); status != http.StatusForbidden || g.world.openUploads() != 0 {
		t.Fatalf("a key without write started an upload: %d", status)
	}
}

func TestAKeyThatLostItsWriteFlagCannotAddAPartCompleteOrAbortAnOpenUpload(t *testing.T) {
	g := newRig(t)
	g.seed()
	ctx := context.Background()
	client := g.client(allKeyID, allSecret)
	id, done := startUpload(t, client, "photos", "open.bin", []byte("one"))
	g.world.keys[allKeyID].key.Permissions.Write = false
	bucket, name := aws.String("photos"), aws.String("open.bin")
	if _, err := client.UploadPart(ctx, &s3.UploadPartInput{Bucket: bucket, Key: name, UploadId: aws.String(id), PartNumber: aws.Int32(2), Body: bytes.NewReader([]byte("two"))}); err == nil {
		t.Error("a part was added by a key without write")
	}
	if _, err := client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: bucket, Key: name, UploadId: aws.String(id), MultipartUpload: &types.CompletedMultipartUpload{Parts: done}}); err == nil {
		t.Error("an upload was completed by a key without write")
	}
	if _, err := client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: bucket, Key: name, UploadId: aws.String(id)}); err == nil {
		t.Error("an upload was aborted by a key without write")
	}
	if g.world.openUploads() != 1 {
		t.Errorf("%d uploads open, want the one left alone", g.world.openUploads())
	}
}

func TestACompleteBodyThatStopsArrivingIsCutAndItsSlotFreed(t *testing.T) {
	g := newRig(t, func(cfg *s3gateway.Config) { cfg.WriteStall = 300 * time.Millisecond; cfg.PerKeyInFlight = 1 })
	client := g.client(rwdKeyID, rwdSecret)
	created, err := client.CreateMultipartUpload(context.Background(), &s3.CreateMultipartUploadInput{Bucket: aws.String("photos"), Key: aws.String("c.bin")})
	if err != nil {
		t.Fatal(err)
	}
	slow := &stalledBody{first: []byte("<CompleteMultipartUpload>"), release: make(chan struct{})}
	defer close(slow.release)
	done := make(chan int, 1)
	go func() {
		status, _ := g.do(t, http.MethodPost, rawPut{path: "/photos/c.bin?uploadId=" + aws.ToString(created.UploadId), keyID: rwdKeyID, secret: rwdSecret, payloadHash: unsignedPayload, body: slow, length: 1000})
		done <- status
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a stalled Complete body was never cut")
	}
	if status, raw := g.put(t, "/photos/after.txt", unsignedPayload, []byte("fine")); status != http.StatusOK {
		t.Fatalf("the slot was not freed: %d %s", status, raw)
	}
}
