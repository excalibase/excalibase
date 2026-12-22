package s3gateway_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/excalibase/provisioning-poc/internal/s3gateway"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/wire"
)

const (
	unsignedPayload     = "UNSIGNED-PAYLOAD"
	streamingSigned     = "STREAMING-AWS4-HMAC-SHA256-PAYLOAD"
	streamingUnsignedTr = "STREAMING-UNSIGNED-PAYLOAD-TRAILER"
)

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

type rawPut struct {
	path, keyID, secret, payloadHash string
	headers                          map[string]string
	// unsigned are headers added after signing, so the signature does not cover them.
	unsigned map[string]string
	// repeated are headers sent more than once.
	repeated map[string][]string
	body     io.Reader
	length   int64
}

// do sends the request signed by a real SDK signer with the payload hash the
// test declares, whatever the body really is.
func (g *rig) do(t *testing.T, method string, p rawPut) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, g.gateway.URL+p.path, p.body)
	req.ContentLength = p.length
	req.Header.Set("X-Amz-Content-Sha256", p.payloadHash)
	for name, value := range p.headers {
		req.Header.Set(name, value)
	}
	for name, values := range p.repeated {
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	creds := aws.Credentials{AccessKeyID: p.keyID, SecretAccessKey: p.secret}
	if err := v4.NewSigner(s3Signing).SignHTTP(context.Background(), creds, req, p.payloadHash, "s3", "us-east-1", *g.clock); err != nil {
		t.Fatal(err)
	}
	for name, value := range p.unsigned {
		req.Header.Set(name, value)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

func (g *rig) put(t *testing.T, path, payloadHash string, body []byte) (int, string) {
	return g.do(t, http.MethodPut, rawPut{path: path, keyID: rwdKeyID, secret: rwdSecret, payloadHash: payloadHash, body: bytes.NewReader(body), length: int64(len(body))})
}

func stored(t *testing.T, g *rig, project, bucket, name string) []byte {
	t.Helper()
	body, ok := g.world.body(project, bucket, name)
	if !ok {
		return nil
	}
	return body
}

func TestPutThenGetRoundTripsByteForByte(t *testing.T) {
	g := newRig(t)
	g.seed()
	ctx := context.Background()
	client := g.client(rwdKeyID, rwdSecret)
	payload := make([]byte, 3<<20+17)
	_, _ = rand.Read(payload)
	out, err := client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("photos"), Key: aws.String("new/big.bin"), Body: bytes.NewReader(payload), ContentType: aws.String("application/octet-stream")})
	if err != nil || aws.ToString(out.ETag) == "" {
		t.Fatalf("PutObject = %v, %v", out, err)
	}
	object, err := client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("photos"), Key: aws.String("new/big.bin")})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(object.Body)
	if sha256.Sum256(got) != sha256.Sum256(payload) {
		t.Fatalf("read back %d bytes that differ from the %d put", len(got), len(payload))
	}
	if g.world.stagedCount() != 0 {
		t.Errorf("%d staged uploads left after a confirmed put", g.world.stagedCount())
	}
}

func TestPutWithAnUnsignedPayloadAndWithAnUnsignedTrailerStream(t *testing.T) {
	g := newRig(t)
	body := []byte("unsigned but whole")
	if status, raw := g.put(t, "/photos/u.txt", unsignedPayload, body); status != http.StatusOK {
		t.Fatalf("unsigned payload: %d %s", status, raw)
	}
	checksum := crc32.ChecksumIEEE(body)
	trailer := base64.StdEncoding.EncodeToString([]byte{byte(checksum >> 24), byte(checksum >> 16), byte(checksum >> 8), byte(checksum)})
	framed := fmt.Sprintf("%x\r\n%s\r\n0\r\nx-amz-checksum-crc32:%s\r\n\r\n", len(body), body, trailer)
	headers := map[string]string{"X-Amz-Decoded-Content-Length": fmt.Sprint(len(body)), "X-Amz-Trailer": "x-amz-checksum-crc32", "Content-Encoding": "aws-chunked"}
	status, raw := g.do(t, http.MethodPut, rawPut{path: "/photos/t.txt", keyID: rwdKeyID, secret: rwdSecret, payloadHash: streamingUnsignedTr, headers: headers, body: strings.NewReader(framed), length: int64(len(framed))})
	if status != http.StatusOK || string(stored(t, g, "proj-1", "photos", "t.txt")) != string(body) {
		t.Fatalf("unsigned trailer stream: %d %s", status, raw)
	}
	before := g.world.stageHits
	bad := strings.Replace(framed, trailer, base64.StdEncoding.EncodeToString([]byte{1, 2, 3, 4}), 1)
	status, raw = g.do(t, http.MethodPut, rawPut{path: "/photos/bad.txt", keyID: rwdKeyID, secret: rwdSecret, payloadHash: streamingUnsignedTr, headers: headers, body: strings.NewReader(bad), length: int64(len(bad))})
	if status != http.StatusBadRequest || stored(t, g, "proj-1", "photos", "bad.txt") != nil || g.world.stagedCount() != 0 || g.world.stageHits != before {
		t.Fatalf("wrong trailer checksum: %d %s staged=%d hits=%d", status, raw, g.world.stagedCount(), g.world.stageHits)
	}
}

func TestAPayloadThatIsNotWhatWasSignedStoresNothingAndLeavesNothingStaged(t *testing.T) {
	g := newRig(t)
	status, raw := g.put(t, "/photos/forged.txt", sha256Hex([]byte("AAAA")), []byte("BBBB"))
	if status != http.StatusBadRequest || !strings.Contains(raw, "XAmzContentSHA256Mismatch") {
		t.Fatalf("hash mismatch: %d %s", status, raw)
	}
	if stored(t, g, "proj-1", "photos", "forged.txt") != nil || g.world.stagedCount() != 0 || g.world.stageHits != 0 {
		t.Fatalf("a refused body was kept or reached the store: staged=%d hits=%d", g.world.stagedCount(), g.world.stageHits)
	}
}

func TestSignedChunkStreamsAreRefusedBecauseTheGatewayHoldsNoSigningKey(t *testing.T) {
	g := newRig(t)
	body := "5;chunk-signature=" + strings.Repeat("0", 64) + "\r\nhello\r\n0;chunk-signature=" + strings.Repeat("0", 64) + "\r\n\r\n"
	headers := map[string]string{"X-Amz-Decoded-Content-Length": "5", "Content-Encoding": "aws-chunked"}
	status, raw := g.do(t, http.MethodPut, rawPut{path: "/photos/s.txt", keyID: rwdKeyID, secret: rwdSecret, payloadHash: streamingSigned, headers: headers, body: strings.NewReader(body), length: int64(len(body))})
	if status != http.StatusNotImplemented || stored(t, g, "proj-1", "photos", "s.txt") != nil || g.world.stageHits != 0 {
		t.Fatalf("signed stream: %d %s hits=%d", status, raw, g.world.stageHits)
	}
}

func TestAPutMustDeclareItsLength(t *testing.T) {
	g := newRig(t)
	status, raw := g.do(t, http.MethodPut, rawPut{path: "/photos/n.txt", keyID: rwdKeyID, secret: rwdSecret, payloadHash: unsignedPayload, body: io.NopCloser(strings.NewReader("x")), length: -1})
	if status != http.StatusLengthRequired || g.world.stageHits != 0 {
		t.Fatalf("no length: %d %s", status, raw)
	}
}

func TestPutRefusalsStoreAndStageNothing(t *testing.T) {
	g := newRig(t)
	g.seed()
	g.world.maxObject = 10
	ctx := context.Background()
	put := func(client *s3.Client, bucket string, size int) error {
		_, err := client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String("x.bin"), Body: bytes.NewReader(make([]byte, size))})
		return err
	}
	cases := map[string]struct {
		err  error
		code string
	}{
		"a read-only key":                  {put(g.client(readKeyID, readSecret), "photos", 5), "AccessDenied"},
		"a key not listing the bucket":     {put(g.client(rwdKeyID, rwdSecret), "backups", 5), "AccessDenied"},
		"another project's bucket":         {put(g.client(otherKeyID, otherSec), "photos", 5), "NoSuchBucket"},
		"an unknown bucket":                {put(g.client(allKeyID, allSecret), "nowhere-at-all", 5), "NoSuchBucket"},
		"an object over the size limit":    {put(g.client(rwdKeyID, rwdSecret), "photos", 11), "EntityTooLarge"},
		"another project's bucket by name": {put(g.client(allKeyID, allSecret), "secrets-of-others", 5), "NoSuchBucket"},
	}
	for name, c := range cases {
		if code := errorCode(t, c.err); code != c.code {
			t.Errorf("%s: code %s, want %s", name, code, c.code)
		}
	}
	if g.world.stageHits != 0 || stored(t, g, "proj-1", "photos", "x.bin") != nil || stored(t, g, "proj-2", "secrets-of-others", "x.bin") != nil {
		t.Fatalf("a refused put reached the store (%d staging hits)", g.world.stageHits)
	}
}

// An empty file is a file. The body is empty but the store must still be told
// its length is zero: Go sends a request whose body is set and whose length is
// zero chunked, and the signed link pins Content-Length: 0.
func TestPutObject_EmptyBodyIsSentWithContentLengthZeroNotChunked(t *testing.T) {
	g := newRig(t)
	g.seed()
	ctx := context.Background()
	client := g.client(rwdKeyID, rwdSecret)
	if _, err := client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("photos"), Key: aws.String("empty.txt"), Body: bytes.NewReader(nil)}); err != nil {
		t.Fatalf("put of an empty object: %v", err)
	}
	body, ok := g.world.body("proj-1", "photos", "empty.txt")
	if !ok || len(body) != 0 {
		t.Fatalf("the empty object was not stored as zero bytes: ok=%v len=%d", ok, len(body))
	}
	if g.world.stageHits != 1 || g.world.stagedCount() != 0 {
		t.Fatalf("staging: hits=%d staged=%d", g.world.stageHits, g.world.stagedCount())
	}
	got, err := client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("photos"), Key: aws.String("empty.txt")})
	if err != nil {
		t.Fatalf("get of an empty object: %v", err)
	}
	defer got.Body.Close()
	raw, _ := io.ReadAll(got.Body)
	if len(raw) != 0 || aws.ToInt64(got.ContentLength) != 0 {
		t.Fatalf("read back %d bytes, length %d", len(raw), aws.ToInt64(got.ContentLength))
	}
	head, err := client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("photos"), Key: aws.String("empty.txt")})
	if err != nil || aws.ToInt64(head.ContentLength) != 0 {
		t.Fatalf("head: %+v, %v", head, err)
	}
}

// The digest of an empty body is checked like any other: the store is not told
// of an empty object whose signature said it was something else.
func TestPutObject_EmptyBodyWithWrongContentSha256IsRefused(t *testing.T) {
	g := newRig(t)
	g.seed()
	status, raw := g.put(t, "/photos/forged-empty.txt", sha256Hex([]byte("AAAA")), nil)
	if status != http.StatusBadRequest || !strings.Contains(raw, "XAmzContentSHA256Mismatch") {
		t.Fatalf("an empty body that is not what was signed: %d %s", status, raw)
	}
	if _, ok := g.world.body("proj-1", "photos", "forged-empty.txt"); ok || g.world.stageHits != 0 || g.world.stagedCount() != 0 {
		t.Fatalf("a refused empty put reached the store: hits=%d staged=%d", g.world.stageHits, g.world.stagedCount())
	}
}

func TestPutObject_EmptyBodyWithTheEmptyDigestIsStored(t *testing.T) {
	g := newRig(t)
	g.seed()
	if status, raw := g.put(t, "/photos/empty-signed.txt", sha256Hex(nil), nil); status != http.StatusOK {
		t.Fatalf("an empty body signed with its own digest: %d %s", status, raw)
	}
	if body, ok := g.world.body("proj-1", "photos", "empty-signed.txt"); !ok || len(body) != 0 {
		t.Fatalf("not stored as zero bytes: ok=%v len=%d", ok, len(body))
	}
}

func TestPutsThatAreNotPlainPutsAreNotImplemented(t *testing.T) {
	g := newRig(t)
	g.seed()
	for name, headers := range map[string]map[string]string{
		"a copy":                  {"X-Amz-Copy-Source": "/photos/hello.txt"},
		"a conditional overwrite": {"If-None-Match": "*"},
		"a conditional match":     {"If-Match": `"etag-hello.txt"`},
	} {
		status, raw := g.do(t, http.MethodPut, rawPut{path: "/photos/c.txt", keyID: rwdKeyID, secret: rwdSecret, payloadHash: unsignedPayload, headers: headers, body: strings.NewReader("x"), length: 1})
		if status != http.StatusNotImplemented || stored(t, g, "proj-1", "photos", "c.txt") != nil {
			t.Errorf("%s: %d %s", name, status, raw)
		}
	}
}

func TestDeleteOneAndDeleteMany(t *testing.T) {
	g := newRig(t)
	g.seed()
	ctx := context.Background()
	client := g.client(allKeyID, allSecret)
	if _, err := client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String("photos"), Key: aws.String("hello.txt")}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String("photos"), Key: aws.String("never-existed.txt")}); err != nil {
		t.Errorf("deleting a missing key must succeed like S3: %v", err)
	}
	_, err := client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("photos"), Key: aws.String("hello.txt")})
	if errorCode(t, err) != "NoSuchKey" {
		t.Fatalf("after delete: %v", err)
	}
	out, err := client.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: aws.String("photos"), Delete: &types.Delete{Objects: []types.ObjectIdentifier{
		{Key: aws.String("docs/c.txt")}, {Key: aws.String("zeta.txt")}, {Key: aws.String("docs/a b.txt")}, {Key: aws.String("../escape")}}}})
	if err != nil || len(out.Deleted) != 3 || len(out.Errors) != 1 || aws.ToString(out.Errors[0].Key) != "../escape" {
		t.Fatalf("DeleteObjects = %+v, %v", out, err)
	}
	list, err := client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String("photos")})
	if err != nil || len(list.Contents) != 0 {
		t.Fatalf("left behind: %v %v", list, err)
	}
	quiet, err := client.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: aws.String("photos"), Delete: &types.Delete{Quiet: aws.Bool(true), Objects: []types.ObjectIdentifier{{Key: aws.String("gone.txt")}}}})
	if err != nil || len(quiet.Deleted) != 0 {
		t.Fatalf("quiet = %+v, %v", quiet, err)
	}
}

func TestDeleteRefusalsKeepEveryObject(t *testing.T) {
	g := newRig(t)
	g.seed()
	ctx := context.Background()
	for name, client := range map[string]*s3.Client{"no delete flag": g.client(rwdKeyID, rwdSecret), "read only": g.client(readKeyID, readSecret)} {
		_, err := client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String("photos"), Key: aws.String("hello.txt")})
		_, manyErr := client.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: aws.String("photos"), Delete: &types.Delete{Objects: []types.ObjectIdentifier{{Key: aws.String("hello.txt")}}}})
		if errorCode(t, err) != "AccessDenied" || errorCode(t, manyErr) != "AccessDenied" {
			t.Errorf("%s: %v / %v", name, err, manyErr)
		}
	}
	_, err := g.client(otherKeyID, otherSec).DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String("photos"), Key: aws.String("hello.txt")})
	if errorCode(t, err) != "NoSuchBucket" {
		t.Errorf("another project deleting: %v", err)
	}
	if string(stored(t, g, "proj-1", "photos", "hello.txt")) != "hello, world" {
		t.Fatal("a refused delete removed the object")
	}
}

func TestADeleteObjectsBodyThatIsNotWhatWasSignedDeletesNothing(t *testing.T) {
	g := newRig(t)
	g.seed()
	signed := `<Delete><Object><Key>zeta.txt</Key></Object></Delete>`
	sent := `<Delete><Object><Key>hello.txt</Key></Object></Delete>`
	status, raw := g.do(t, http.MethodPost, rawPut{path: "/photos?delete", keyID: allKeyID, secret: allSecret, payloadHash: sha256Hex([]byte(signed)), body: strings.NewReader(sent), length: int64(len(sent))})
	if status != http.StatusBadRequest || string(stored(t, g, "proj-1", "photos", "hello.txt")) != "hello, world" {
		t.Fatalf("forged delete body: %d %s", status, raw)
	}
}

func TestAStolenServiceTokenAloneWritesAndDeletesNothing(t *testing.T) {
	g := newRig(t)
	g.seed()
	grantless := `"accessKeyId":"` + allKeyID + `","grant":"","bucket":"photos"`
	for name, body := range map[string]string{
		"put":        `{` + grantless + `,"key":"evil.txt","size":4,"contentType":"text/plain"}`,
		"putdone":    `{` + grantless + `,"key":"evil.txt","uploadId":"upl_1","grant":""}`,
		"delete":     `{` + grantless + `,"key":"hello.txt"}`,
		"deletemany": `{` + grantless + `,"keys":["hello.txt"]}`,
	} {
		req, _ := http.NewRequest(http.MethodPost, g.control.URL+"/internal/s3gateway/"+name, strings.NewReader(body))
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
	if g.world.stageHits != 0 || string(stored(t, g, "proj-1", "photos", "hello.txt")) != "hello, world" {
		t.Fatal("a bare service token changed state")
	}
}

func TestAGrantForOneCallCannotBeSpentOnAnother(t *testing.T) {
	g := newRig(t)
	g.seed()
	grant := g.authorizeGrant(t, allKeyID, allSecret, http.MethodGet, "/photos/hello.txt")
	for name, call := range map[string]string{
		"put":    `{"accessKeyId":"` + allKeyID + `","grant":"` + grant + `","bucket":"photos","key":"hello.txt","size":1,"contentType":"text/plain"}`,
		"delete": `{"accessKeyId":"` + allKeyID + `","grant":"` + grant + `","bucket":"photos","key":"hello.txt"}`,
	} {
		if status := g.controlStatus(t, name, call); status != http.StatusForbidden {
			t.Errorf("a read grant spent on %s: %d", name, status)
		}
	}
	del := g.authorizeGrant(t, allKeyID, allSecret, http.MethodDelete, "/photos/zeta.txt")
	other := `{"accessKeyId":"` + allKeyID + `","grant":"` + del + `","bucket":"photos","key":"hello.txt"}`
	if status := g.controlStatus(t, "delete", other); status != http.StatusForbidden {
		t.Errorf("a grant for zeta.txt deleted hello.txt: %d", status)
	}
	if string(stored(t, g, "proj-1", "photos", "hello.txt")) != "hello, world" {
		t.Fatal("hello.txt was deleted")
	}
}

func TestAClientThatStopsSendingIsCutAndItsSlotFreed(t *testing.T) {
	g := newRig(t, func(cfg *s3gateway.Config) { cfg.WriteStall = 300 * time.Millisecond; cfg.PerKeyInFlight = 1 })
	slow := &stalledBody{first: []byte("abc"), release: make(chan struct{})}
	defer close(slow.release)
	done := make(chan int, 1)
	go func() {
		status, _ := g.do(t, http.MethodPut, rawPut{path: "/photos/slow.bin", keyID: rwdKeyID, secret: rwdSecret, payloadHash: unsignedPayload, body: slow, length: 1000})
		done <- status
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a stalled upload was never cut")
	}
	if status, raw := g.put(t, "/photos/after.txt", unsignedPayload, []byte("fine")); status != http.StatusOK {
		t.Fatalf("the slot was not freed: %d %s", status, raw)
	}
	if stored(t, g, "proj-1", "photos", "slow.bin") != nil || g.world.stagedCount() != 0 {
		t.Fatal("a cut upload left bytes behind")
	}
}

func TestADeleteBodyThatStopsArrivingIsCutAndItsSlotFreed(t *testing.T) {
	g := newRig(t, func(cfg *s3gateway.Config) { cfg.WriteStall = 300 * time.Millisecond; cfg.PerKeyInFlight = 1 })
	slow := &stalledBody{first: []byte("<Delete>"), release: make(chan struct{})}
	defer close(slow.release)
	done := make(chan int, 1)
	go func() {
		status, _ := g.do(t, http.MethodPost, rawPut{path: "/photos?delete", keyID: allKeyID, secret: allSecret, payloadHash: unsignedPayload, body: slow, length: 1000})
		done <- status
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a stalled delete body was never cut")
	}
	if status, raw := g.put(t, "/photos/after.txt", unsignedPayload, []byte("fine")); status != http.StatusOK {
		t.Fatalf("the slot was not freed: %d %s", status, raw)
	}
}

type stalledBody struct {
	first   []byte
	release chan struct{}
	sent    bool
}

func (s *stalledBody) Read(p []byte) (int, error) {
	if !s.sent {
		s.sent = true
		return copy(p, s.first), nil
	}
	<-s.release
	return 0, io.EOF
}

func TestAKeyThatLostItsFlagAfterAuthorizingCannotFinishTheCall(t *testing.T) {
	g := newRig(t)
	g.seed()
	put := g.authorizeGrant(t, allKeyID, allSecret, http.MethodPut, "/photos/late.txt")
	del := g.authorizeGrant(t, allKeyID, allSecret, http.MethodDelete, "/photos/hello.txt")
	g.world.keys[allKeyID].key.Permissions.Write = false
	g.world.keys[allKeyID].key.Permissions.Delete = false
	begin := `{"accessKeyId":"` + allKeyID + `","grant":"` + put + `","bucket":"photos","key":"late.txt","size":4,"contentType":"text/plain"}`
	remove := `{"accessKeyId":"` + allKeyID + `","grant":"` + del + `","bucket":"photos","key":"hello.txt"}`
	if status := g.controlStatus(t, wire.Put, begin); status != http.StatusForbidden {
		t.Errorf("a put by a key that lost write: %d", status)
	}
	if status := g.controlStatus(t, wire.Delete, remove); status != http.StatusForbidden {
		t.Errorf("a delete by a key that lost delete: %d", status)
	}
	if g.world.stageHits != 0 || string(stored(t, g, "proj-1", "photos", "hello.txt")) != "hello, world" {
		t.Fatal("a key without the flag changed state")
	}
}

func TestAPutTicketConfirmsOnlyItsOwnUpload(t *testing.T) {
	g := newRig(t)
	g.seed()
	grant := g.authorizeGrant(t, allKeyID, allSecret, http.MethodPut, "/photos/mine.txt")
	status, raw := g.controlCall(t, wire.Put, `{"accessKeyId":"`+allKeyID+`","grant":"`+grant+`","bucket":"photos","key":"mine.txt","size":4,"contentType":"text/plain"}`)
	if status != http.StatusOK {
		t.Fatalf("begin: %d %s", status, raw)
	}
	var begun wire.PutResponse
	if err := json.Unmarshal([]byte(raw), &begun); err != nil || begun.Ticket == "" {
		t.Fatalf("begin reply %s: %v", raw, err)
	}
	g.world.staged["proj-1/photos/upl_other"] = []byte("another upload")
	finish := func(key, upload string) int {
		return g.controlStatus(t, wire.PutDone, `{"accessKeyId":"`+allKeyID+`","ticket":"`+begun.Ticket+`","bucket":"photos","key":"`+key+`","uploadId":"`+upload+`"}`)
	}
	if status := finish("mine.txt", "upl_other"); status != http.StatusForbidden {
		t.Errorf("the ticket confirmed another upload: %d", status)
	}
	if status := finish("hello.txt", begun.UploadID); status != http.StatusForbidden {
		t.Errorf("the ticket confirmed the upload onto another key: %d", status)
	}
	if string(stored(t, g, "proj-1", "photos", "hello.txt")) != "hello, world" || stored(t, g, "proj-1", "photos", "mine.txt") != nil {
		t.Fatal("a refused confirmation changed the catalogue")
	}
}

func TestDeleteObjectsNamesAtMostAThousandKeys(t *testing.T) {
	g := newRig(t)
	g.seed()
	var body strings.Builder
	body.WriteString("<Delete>")
	for i := range 1001 {
		fmt.Fprintf(&body, "<Object><Key>k%d</Key></Object>", i)
	}
	body.WriteString("</Delete>")
	status, raw := g.do(t, http.MethodPost, rawPut{path: "/photos?delete", keyID: allKeyID, secret: allSecret, payloadHash: unsignedPayload, body: strings.NewReader(body.String()), length: int64(body.Len())})
	if status != http.StatusBadRequest || !strings.Contains(raw, "MalformedXML") {
		t.Fatalf("1001 keys: %d %s", status, raw)
	}
	grant := g.authorizeGrantWith(t, allKeyID, allSecret, http.MethodPost, "/photos", "delete=")
	keys := strings.TrimSuffix(strings.Repeat(`"k",`, 1001), ",")
	direct := `{"accessKeyId":"` + allKeyID + `","grant":"` + grant + `","bucket":"photos","keys":[` + keys + `]}`
	if status := g.controlStatus(t, wire.DeleteMany, direct); status != http.StatusBadRequest {
		t.Errorf("1001 keys straight to the control plane: %d", status)
	}
}

func TestTheStoreIsNeverHandedAWholeBodyThatFailedItsDigest(t *testing.T) {
	var store *wholeBodies
	g := newRig(t, countingWholeBodies(&store))
	body := []byte("unsigned but whole")
	checksum := crc32.ChecksumIEEE(body)
	trailer := base64.StdEncoding.EncodeToString([]byte{byte(checksum >> 24), byte(checksum >> 16), byte(checksum >> 8), byte(checksum)})
	framed := fmt.Sprintf("%x\r\n%s\r\n0\r\nx-amz-checksum-crc32:%s\r\n\r\n", len(body), body, trailer)
	headers := map[string]string{"X-Amz-Decoded-Content-Length": fmt.Sprint(len(body)), "X-Amz-Trailer": "x-amz-checksum-crc32", "Content-Encoding": "aws-chunked"}
	bad := strings.Replace(framed, trailer, base64.StdEncoding.EncodeToString([]byte{1, 2, 3, 4}), 1)
	status, raw := g.do(t, http.MethodPut, rawPut{path: "/photos/bad.txt", keyID: rwdKeyID, secret: rwdSecret, payloadHash: streamingUnsignedTr, headers: headers, body: strings.NewReader(bad), length: int64(len(bad))})
	if status != http.StatusBadRequest || store.count() != 0 {
		t.Fatalf("a bad trailer checksum: %d %s, %d whole bodies reached the store", status, raw, store.count())
	}
	status, raw = g.put(t, "/photos/forged.txt", sha256Hex([]byte("AAAA")), []byte("BBBB"))
	if status != http.StatusBadRequest || store.count() != 0 {
		t.Fatalf("a payload that is not what was signed: %d %s, %d whole bodies reached the store", status, raw, store.count())
	}
	if status, raw = g.put(t, "/photos/good.txt", sha256Hex([]byte("CCCC")), []byte("CCCC")); status != http.StatusOK || store.count() != 1 {
		t.Fatalf("a good put: %d %s, %d whole bodies (want exactly 1)", status, raw, store.count())
	}
}

func TestAPutThatKeepsMovingPastItsDeadlineIsCutBeforeItsTicketCanExpire(t *testing.T) {
	g := newRig(t, func(cfg *s3gateway.Config) { cfg.PutDeadline = 400 * time.Millisecond })
	drip := &dripBody{every: 40 * time.Millisecond, stop: make(chan struct{})}
	defer close(drip.stop)
	done := make(chan struct {
		status int
		raw    string
	}, 1)
	go func() {
		status, raw := g.do(t, http.MethodPut, rawPut{path: "/photos/slow.bin", keyID: rwdKeyID, secret: rwdSecret, payloadHash: unsignedPayload, body: drip, length: 100000})
		done <- struct {
			status int
			raw    string
		}{status, raw}
	}()
	select {
	case got := <-done:
		if got.status != http.StatusBadRequest || !strings.Contains(got.raw, "RequestTimeout") {
			t.Fatalf("a put past its deadline: %d %s", got.status, got.raw)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a put that kept moving was never cut at its deadline")
	}
	if stored(t, g, "proj-1", "photos", "slow.bin") != nil || g.world.stagedCount() != 0 {
		t.Fatal("a put cut at its deadline left bytes behind")
	}
}

// dripBody sends one byte at a time, steadily, so the stall cut-off never fires.
type dripBody struct {
	every time.Duration
	stop  chan struct{}
}

func (d *dripBody) Read(p []byte) (int, error) {
	select {
	case <-time.After(d.every):
		p[0] = 'x'
		return 1, nil
	case <-d.stop:
		return 0, io.ErrUnexpectedEOF
	}
}

// trickleBody sends one byte per tick, so the stall timer never fires.
type trickleBody struct {
	tick time.Duration
	left int
}

func (b *trickleBody) Read(p []byte) (int, error) {
	if b.left == 0 {
		return 0, io.EOF
	}
	time.Sleep(b.tick)
	b.left--
	p[0] = ' '
	return 1, nil
}

func TestADeleteBodyThatTricklesInIsCutAtItsOverallDeadline(t *testing.T) {
	g := newRig(t, func(cfg *s3gateway.Config) {
		cfg.WriteStall = 2 * time.Second
		cfg.DeleteBodyDeadline = 400 * time.Millisecond
	})
	body := &trickleBody{tick: 50 * time.Millisecond, left: 400}
	done := make(chan int, 1)
	go func() {
		status, _ := g.do(t, http.MethodPost, rawPut{path: "/photos?delete", keyID: allKeyID, secret: allSecret, payloadHash: unsignedPayload, body: body, length: 400})
		done <- status
	}()
	select {
	case status := <-done:
		if status != http.StatusBadRequest {
			t.Fatalf("a trickled delete body answered %d, want 400 RequestTimeout", status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a delete body that trickles in was never cut")
	}
}
