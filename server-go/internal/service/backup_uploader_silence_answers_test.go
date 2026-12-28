package service

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func servedBy(t *testing.T, h http.HandlerFunc) *AWSS3Uploader {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	return uploaderFor(t, srv.URL, testStoreSilence)
}

// The SDK's upload manager reads the upload id without looking, and its panic would stop the server.
func TestAStartAnsweredWithNothingFailsTheUpload(t *testing.T) {
	up := servedBy(t, func(http.ResponseWriter, *http.Request) {})
	if _, err := up.Upload(context.Background(), "b", "k", bytes.NewReader(make([]byte, 12<<20))); err == nil {
		t.Fatal("the upload succeeded")
	}
}

func TestAnAbortTheStoreRefusesStillEndsTheUpload(t *testing.T) {
	store := &stallingStore{}
	var aborts atomic.Int32
	up := servedBy(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Query().Get("partNumber") > "1":
			w.WriteHeader(http.StatusForbidden)
		case r.Method == http.MethodDelete:
			aborts.Add(1)
			w.WriteHeader(http.StatusForbidden)
		default:
			store.answer(w, r)
		}
	})
	if _, err := up.Upload(context.Background(), "b", "k", bytes.NewReader(make([]byte, 12<<20))); err == nil || aborts.Load() == 0 {
		t.Fatalf("upload: %v, aborts %d", err, aborts.Load())
	}
}

// The parts are joined and nothing after that is answered. The backup still ends, in a few limits.
func TestAStoreThatHangsAfterTheJoinEndsTheBackup(t *testing.T) {
	adapter, _, _, _, records := setupDockerAdapter(t)
	store, quit := &stallingStore{}, make(chan struct{})
	var joined atomic.Bool
	adapter.uploader = servedBy(t, func(w http.ResponseWriter, r *http.Request) {
		if joined.Load() {
			<-quit
			panic(http.ErrAbortHandler)
		}
		store.answer(w, r)
		if r.Method == http.MethodPost && r.URL.Query().Has("uploadId") {
			joined.Store(true)
		}
	})
	t.Cleanup(func() { close(quit) }) // before the server is closed
	adapter.runner = &sizedRunner{size: 12 << 20}
	ended := make(chan error, 1)
	go func() {
		_, err := adapter.TriggerManual(context.Background(), backupInstance("joined"))
		ended <- err
	}()
	select {
	case <-ended:
	case <-time.After(10 * testStoreSilence):
		t.Fatal("the backup still waits for the store")
	}
	saved, _ := records.ListByProject(context.Background(), "joined")
	if len(saved) != 1 || saved[0].Status == "RUNNING" || !joined.Load() {
		t.Errorf("joined %v, records %+v", joined.Load(), saved)
	}
}
