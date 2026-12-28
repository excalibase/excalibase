package service

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws/retry"
)

// metLimit is a connection whose read meets the limit; the transport closes it, and the write sees only that.
type metLimit struct{ net.Conn }

func (metLimit) SetDeadline(time.Time) error { return nil }
func (metLimit) Read([]byte) (int, error) {
	return 0, &net.OpError{Op: "read", Err: os.ErrDeadlineExceeded}
}
func (metLimit) Write([]byte) (int, error) { return 0, &net.OpError{Op: "write", Err: net.ErrClosed} }

func TestTheOtherSideOfASilentConnectionIsNotTriedAgain(t *testing.T) {
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	conn := endingConn(metLimit{left}, time.Second)
	_, _ = conn.Read(make([]byte, 1))
	_, err := conn.Write([]byte("x"))
	if retry.NewStandard().IsErrorRetryable(err) {
		t.Errorf("the SDK would send it again after %v", err)
	}
}

// The store takes the first part and then stops reading, so both sides of the other connections wait.
type deafStore struct {
	stallingStore
	quit  chan struct{}
	tries map[string]int
	since time.Time
}

func (s *deafStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if part := r.URL.Query().Get("partNumber"); part > "1" {
		s.mu.Lock()
		s.tries[part]++
		if s.since.IsZero() {
			s.since = time.Now()
		}
		s.mu.Unlock()
		<-s.quit
		panic(http.ErrAbortHandler)
	}
	s.answer(w, r)
}

func TestManyHungUploadsAreEachSentOnce(t *testing.T) {
	const limit = 4 * time.Second
	data := make([]byte, 16<<20)
	var wg sync.WaitGroup
	for i := range 40 {
		if i%8 == 0 {
			time.Sleep(300 * time.Millisecond)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			store := &deafStore{quit: make(chan struct{}), tries: map[string]int{}}
			srv := httptest.NewServer(store)
			defer func() { close(store.quit); srv.CloseClientConnections(); srv.Close() }()
			up, err := NewAWSS3Uploader(context.Background(), AWSS3UploaderConfig{AccessKeyID: "k", SecretAccessKey: "s",
				Endpoint: srv.URL, UsePathStyle: true, silence: limit})
			if err != nil {
				t.Error(err)
				return
			}
			hungUploadIsSentOnce(t, up, store, data, limit)
		}()
	}
	wg.Wait()
}

// Over TLS a connection says goodbye when it is closed. On a silent one that must not wait for a second limit.
func TestManyHungUploadsOverTLSEndWithinTheLimit(t *testing.T) {
	const limit = 4 * time.Second
	data := make([]byte, 32<<20)
	var wg sync.WaitGroup
	defer wg.Wait()
	for range 12 {
		store := &deafStore{quit: make(chan struct{}), tries: map[string]int{}}
		srv := privateStore(t, store.ServeHTTP)
		t.Cleanup(func() { close(store.quit) })
		up := uploaderFor(t, srv.URL, limit)
		wg.Add(1)
		go func() {
			defer wg.Done()
			hungUploadIsSentOnce(t, up, store, data, limit)
		}()
	}
}

func hungUploadIsSentOnce(t *testing.T, up *AWSS3Uploader, store *deafStore, data []byte, limit time.Duration) {
	_, err := up.Upload(context.Background(), "b", "k", bytes.NewReader(data))
	store.mu.Lock()
	defer store.mu.Unlock()
	if err == nil || store.since.IsZero() {
		t.Errorf("upload: %v", err)
		return
	}
	if took := time.Since(store.since); took > limit*3/2 {
		t.Errorf("ended %s after the store went deaf, limit %s", took, limit)
	}
	for part, tries := range store.tries {
		if tries != 1 {
			t.Errorf("part %s was sent %d times", part, tries)
		}
	}
}
