package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

func readingUploader(t *testing.T) *AWSS3Uploader {
	t.Helper()
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/gone"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `<Error><Code>NoSuchKey</Code></Error>`)
		case r.Header.Get("Range") == "bytes=100-200":
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			_, _ = io.WriteString(w, `<Error><Code>InvalidRange</Code></Error>`)
		case r.Header.Get("Range") == "bytes=2-4":
			w.Header().Set("Content-Range", "bytes 2-4/11")
			w.Header().Set("ETag", `"abc"`)
			w.WriteHeader(http.StatusPartialContent)
			_, _ = io.WriteString(w, "llo")
		default:
			w.Header().Set("ETag", `"abc"`)
			w.Header().Set("Content-Length", "11")
			w.Header().Set("Last-Modified", "Mon, 02 Jan 2026 15:04:05 GMT")
			if r.Method == http.MethodGet {
				_, _ = io.WriteString(w, "hello world")
			}
		}
	}))
	t.Cleanup(store.Close)
	uploader, err := NewAWSS3Uploader(context.Background(), AWSS3UploaderConfig{AccessKeyID: "k", SecretAccessKey: "s", Endpoint: store.URL, UsePathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	return uploader
}

func TestTheBackupStoreAnswersWhatAStreamNeeds(t *testing.T) {
	uploader, ctx := readingUploader(t), context.Background()
	head, err := uploader.Head(ctx, "b", "k")
	if err != nil || head.ContentLength != 11 || head.ETag != "abc" || head.LastModified.IsZero() || head.Body != nil {
		t.Fatalf("head %+v %v", head, err)
	}
	full, err := uploader.Get(ctx, "b", "k", "")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(full.Body)
	if string(body) != "hello world" || full.Partial {
		t.Fatalf("full %q %+v", body, full)
	}
	part, err := uploader.Get(ctx, "b", "k", "bytes=2-4")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(part.Body)
	if string(body) != "llo" || !part.Partial || part.ContentRange != "bytes 2-4/11" || part.ContentLength != 3 {
		t.Fatalf("part %q %+v", body, part)
	}
}

func TestTheBackupStoreTellsAMissingObjectAndAnImpossibleRange(t *testing.T) {
	uploader, ctx := readingUploader(t), context.Background()
	if _, err := uploader.Get(ctx, "b", "k", "bytes=100-200"); !errors.Is(err, storagesvc.ErrRangeNotSatisfiable) {
		t.Fatalf("range: %v", err)
	}
	if _, err := uploader.Get(ctx, "b", "gone", ""); !errors.Is(err, storagesvc.ErrObjectNotFound) {
		t.Fatalf("get: %v", err)
	}
	if _, err := uploader.Head(ctx, "b", "gone"); !errors.Is(err, storagesvc.ErrObjectNotFound) {
		t.Fatalf("head: %v", err)
	}
}
