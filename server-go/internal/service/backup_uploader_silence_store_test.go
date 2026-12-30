package service

import (
	"bytes"
	"context"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func uploaderFor(t *testing.T, url string, silence time.Duration) *AWSS3Uploader {
	t.Helper()
	up, err := NewAWSS3Uploader(context.Background(), AWSS3UploaderConfig{AccessKeyID: "k", SecretAccessKey: "s",
		Endpoint: url, UsePathStyle: true, silence: silence})
	if err != nil {
		t.Fatal(err)
	}
	return up
}

// privateStore serves over TLS with a certificate only AWS_CA_BUNDLE names, and offers HTTP/2.
func privateStore(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	bundle := filepath.Join(t.TempDir(), "ca.pem")
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(bundle, cert, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CA_BUNDLE", bundle)
	return srv
}

func TestAPrivateCertificateNamedByAWSCABundleIsTrusted(t *testing.T) {
	srv := privateStore(t, (&stallingStore{}).answer)
	if _, err := uploaderFor(t, srv.URL, testStoreSilence).List(context.Background(), "b", "p"); err != nil {
		t.Fatalf("List: %v", err)
	}
}

// A restore stops reading while the database is busy. That is our own pause, not a silent store.
func TestAPausedReadFromAnHTTP2StoreIsNotCut(t *testing.T) {
	const size = 48 << 20
	srv := privateStore(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(make([]byte, size)) })
	body, err := uploaderFor(t, srv.URL, testStoreSilence).Download(context.Background(), "b", "k")
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	first, err := io.CopyN(io.Discard, body, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * testStoreSilence)
	if rest, err := io.Copy(io.Discard, body); err != nil || first+rest != size {
		t.Errorf("read %d of %d after the pause: %v", first+rest, size, err)
	}
}

// thinLine is a store's side of a slow uplink: all its connections together read rate bytes a second, and
// the small receive buffer leaves the rest waiting in the sender.
type thinLine struct {
	net.Listener
	rate float64
	mu   sync.Mutex
	next time.Time
}

func (l *thinLine) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	if err := conn.(*net.TCPConn).SetReadBuffer(64 << 10); err != nil {
		return nil, err
	}
	return thinConn{conn, l}, nil
}

type thinConn struct {
	net.Conn
	line *thinLine
}

func (c thinConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p[:min(len(p), 16<<10)])
	c.line.mu.Lock()
	if now := time.Now(); c.line.next.Before(now) {
		c.line.next = now
	}
	c.line.next = c.line.next.Add(time.Duration(float64(n) / c.line.rate * float64(time.Second)))
	wait := time.Until(c.line.next)
	c.line.mu.Unlock()
	time.Sleep(wait)
	return n, err
}

// Each part takes several limits and keeps moving. What the system still holds after the last write has to
// reach the store within one limit.
func TestAHealthyUploadOverAThinLineIsSent(t *testing.T) {
	store := &stallingStore{}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(store.answer))
	srv.Listener = &thinLine{Listener: srv.Listener, rate: 1.2e6}
	srv.Start()
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	at := time.Now()
	if _, err := uploaderFor(t, srv.URL, testStoreSilence).Upload(context.Background(), "b", "k", bytes.NewReader(make([]byte, 12<<20))); err != nil {
		t.Fatalf("Upload after %s: %v", time.Since(at), err)
	}
	if took := time.Since(at); took < 2*testStoreSilence {
		t.Fatalf("the upload took only %s, so it proves nothing", took)
	}
}
