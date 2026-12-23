package handler

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

// Every object streamed out of this process (a bucket's file, a held backup) has the same two guards: the store is
// given up when it brings nothing for the stall time, and the client when it takes nothing for it. Neither limits how
// long a whole transfer runs.

type objectOpen func(ctx context.Context) (*storagesvc.StreamedObject, error)

func stallOr(stall time.Duration) time.Duration {
	if stall == 0 {
		return linkReadStall
	}
	return stall
}

// openStalled opens an object under a context the guard can cancel: an open, or later a read of the body, that brings
// nothing for stall is cancelled. The caller releases it once the body has been sent.
func openStalled(parent context.Context, stall time.Duration, open objectOpen) (*storagesvc.StreamedObject, context.CancelFunc, error) {
	ctx, cancel := context.WithCancel(parent)
	timer := time.AfterFunc(stall, cancel)
	obj, err := open(ctx)
	timer.Stop()
	if err != nil {
		cancel()
		return nil, nil, err
	}
	if obj.Body != nil {
		obj.Body = &storeStallReader{ReadCloser: obj.Body, cancel: cancel, stall: stall}
	}
	return obj, cancel, nil
}

// writeStalled is writeObject to a client that must keep taking the bytes. It answers how many were sent.
func writeStalled(w http.ResponseWriter, r *http.Request, stall time.Duration, obj *storagesvc.StreamedObject, oh objectHeaders) int64 {
	client := &clientStallWriter{ResponseWriter: w, control: http.NewResponseController(w), stall: stall}
	writeObject(client, r, obj, oh)
	return client.sent
}

// storeStallReader cancels the store's request when one read brings nothing for the stall time.
type storeStallReader struct {
	io.ReadCloser
	cancel context.CancelFunc
	stall  time.Duration
}

func (s *storeStallReader) Read(p []byte) (int, error) {
	timer := time.AfterFunc(s.stall, s.cancel)
	defer timer.Stop()
	return s.ReadCloser.Read(p)
}

// clientStallWriter gives the client the stall time to take each next piece, however long the whole file takes.
// The server lifts the deadline itself when the request ends.
type clientStallWriter struct {
	http.ResponseWriter
	control *http.ResponseController
	stall   time.Duration
	sent    int64
}

func (c *clientStallWriter) Write(p []byte) (int, error) {
	_ = c.control.SetWriteDeadline(time.Now().Add(c.stall))
	n, err := c.ResponseWriter.Write(p)
	c.sent += int64(n)
	return n, err
}
