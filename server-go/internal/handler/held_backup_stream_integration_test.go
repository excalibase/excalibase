//go:build integration

package handler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	heldObjectSize = int64(300 << 20)
	heldCutAt      = int64(100 << 20)
)

// generated is the object's content, made as it is read so no copy of it is ever held.
func generated() io.Reader { return io.LimitReader(rand.New(rand.NewSource(1136)), heldObjectSize) }

// hashFrom is the sha256 of the object's bytes from offset for n bytes.
func hashFrom(t *testing.T, offset, n int64) string {
	t.Helper()
	src := generated()
	if _, err := io.CopyN(io.Discard, src, offset); err != nil {
		t.Fatal(err)
	}
	sum := sha256.New()
	if _, err := io.CopyN(sum, src, n); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(sum.Sum(nil))
}

func fetchHeld(t *testing.T, client *http.Client, address string, header map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, address, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	// The cut download gives its slot back a moment after the client goes.
	for deadline := time.Now().Add(20 * time.Second); ; {
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusServiceUnavailable || time.Now().After(deadline) {
			return response
		}
		_ = response.Body.Close()
		<-time.After(100 * time.Millisecond)
	}
}

// bodyHash reads the whole answer, which must be the status and the length asked for, and hashes it.
func bodyHash(t *testing.T, response *http.Response, status int, length int64) string {
	t.Helper()
	defer response.Body.Close()
	sum := sha256.New()
	n, err := io.Copy(sum, response.Body)
	if err != nil || response.StatusCode != status || n != length {
		t.Fatalf("answer %d with %d bytes of %d: %v", response.StatusCode, n, length, err)
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// A 300 MiB held backup downloads through a link on the platform's own address, by range, and resumes after a cut,
// with the platform holding a small buffer of it (EXC-1136).
func TestIntegration_AHeldBackupStreamsThroughOurHost(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	const bucket, key = "excalibase-int-held", "database/prj-1/db/hb-1.dump"
	_, endpoint := startLocalStackS3(ctx, t, bucket)
	config := service.AWSS3UploaderConfig{AccessKeyID: "test", SecretAccessKey: "test", Region: "us-east-1", Endpoint: endpoint, UsePathStyle: true}
	uploader, err := service.NewAWSS3Uploader(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := uploader.Upload(ctx, bucket, key, generated()); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewUnstartedServer(nil)
	origin := "http://" + server.Listener.Addr().String()
	record := storage.RetainedServiceBackup{ID: "hb-1", OrgID: "o1", ContainerID: "prj-1", ContainerName: "shop", Kind: "database",
		Type: "pg_dump", Status: "COMPLETED", Location: "s3://" + bucket + "/" + key}
	source := &fakeHeldBackups{byOrg: map[string][]storage.RetainedServiceBackup{"o1": {record}}}
	restorer := service.NewHeldBackupRestorer(service.HeldBackupRestorerDeps{Backups: source, LinkOrigin: origin,
		Storage: service.StaticBackupStorage(&domain.S3Credentials{Bucket: bucket, SecretAccessKey: "test"}),
		Open:    func(context.Context, *domain.S3Credentials) (service.HeldObjectStore, error) { return uploader, nil }})
	h := NewRetainedBackupsHandler(source, roleMember{"o1", "u1", "admin"})
	h.SetActions(restorer)
	router := chi.NewRouter()
	h.LinkRoutes(router)
	server.Config.Handler = router
	server.Start()
	defer server.Close()

	link, err := restorer.DownloadLink(ctx, service.HeldDownloadRequest{OrgID: "o1", BackupID: "hb-1", ActorID: "u1"})
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(link.URL)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{bucket, "database", "prj-1", strings.TrimPrefix(endpoint, "http://")} {
		if strings.Contains(parsed.Path+parsed.RawQuery+parsed.Host, leak) {
			t.Fatalf("the link shows %q: %s", leak, link.URL)
		}
	}
	client := server.Client()

	want := heldHashes{whole: hashFrom(t, 0, heldObjectSize), head: hashFrom(t, 0, heldCutAt),
		middle: hashFrom(t, heldCutAt, 1<<20), rest: hashFrom(t, heldCutAt, heldObjectSize-heldCutAt)}
	runtime.GC()
	peak := peakHeap(func() {
		etag := readWholeAndARange(t, client, link.URL, want)
		cutAndResume(t, client, link.URL, etag, want)
	})
	t.Logf("peak live heap while serving a %d MiB backup: %.0f MiB", heldObjectSize>>20, peak)
	if peak > 64 {
		t.Fatalf("peak heap %.0f MiB: the object is being held", peak)
	}
}

type heldHashes struct{ whole, head, middle, rest string }

func heldRangeFrom(from int64, to string) string {
	return "bytes=" + strconv.FormatInt(from, 10) + "-" + to
}

func readWholeAndARange(t *testing.T, client *http.Client, link string, want heldHashes) (etag string) {
	t.Helper()
	full := fetchHeld(t, client, link, nil)
	etag = full.Header.Get("ETag")
	if got := bodyHash(t, full, http.StatusOK, heldObjectSize); got != want.whole {
		t.Fatal("the whole file differs")
	}
	part := fetchHeld(t, client, link, map[string]string{"Range": heldRangeFrom(heldCutAt, strconv.FormatInt(heldCutAt+1<<20-1, 10))})
	if got := bodyHash(t, part, http.StatusPartialContent, 1<<20); got != want.middle {
		t.Fatal("the middle range differs")
	}
	return etag
}

func cutAndResume(t *testing.T, client *http.Client, link, etag string, want heldHashes) {
	t.Helper()
	cut := fetchHeld(t, client, link, nil)
	sum := sha256.New()
	if _, err := io.CopyN(sum, cut.Body, heldCutAt); err != nil {
		t.Fatal(err)
	}
	_ = cut.Body.Close()
	if hex.EncodeToString(sum.Sum(nil)) != want.head {
		t.Fatal("the bytes before the cut differ")
	}
	resumed := fetchHeld(t, client, link, map[string]string{"Range": heldRangeFrom(heldCutAt, ""), "If-Range": etag})
	if got := bodyHash(t, resumed, http.StatusPartialContent, heldObjectSize-heldCutAt); got != want.rest {
		t.Fatal("the resumed part differs")
	}
}
