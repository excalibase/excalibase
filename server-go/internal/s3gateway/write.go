package s3gateway

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/s3gateway/s3op"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/sigv4"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/wire"
)

// maxDeleteBody bounds a DeleteObjects body: 1000 keys of S3's longest length.
const maxDeleteBody = 4 << 20

func notImplemented(message string) *sigv4.Error {
	return &sigv4.Error{Status: http.StatusNotImplemented, Code: "NotImplemented", Message: message}
}

// unsupportedPutHeaders turn a put into something else: a copy, or a write
// that must not replace what is there. Honouring none of them silently would
// be wrong, so they are refused.
var unsupportedPutHeaders = []string{
	"X-Amz-Copy-Source", "If-Match", "If-None-Match", "X-Amz-Server-Side-Encryption-Customer-Algorithm",
}

func refuseUnsupportedPut(r *http.Request) error {
	for _, name := range unsupportedPutHeaders {
		if r.Header.Get(name) != "" {
			return notImplemented("this kind of put is not supported: " + name)
		}
	}
	return nil
}

// putObject stages the body on the link the control plane names, then asks it
// to accept the upload. The body is read through the signature's own checks:
// a digest that does not match fails the stage, and a failed stage is never
// confirmed, so the catalogue never records bytes the signature did not cover.
func (s *Server) putObject(w http.ResponseWriter, r *http.Request, c caller, request s3op.Request) {
	if err := refuseUnsupportedPut(r); err != nil {
		writeError(w, r, err)
		return
	}
	metadata, err := userMetadata(c.auth, r.Header)
	if err != nil {
		writeError(w, r, err)
		return
	}
	body, err := c.auth.Body(r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	ctx := r.Context()
	ticket, err := s.cfg.Control.BeginPut(ctx, wire.PutRequest{
		AccessKeyID: c.keyID, Grant: c.grant, Bucket: request.Bucket, Key: request.Key,
		Size: body.Length(), ContentType: r.Header.Get(headerContentType), Metadata: metadata,
	})
	if err != nil {
		writeError(w, r, err)
		return
	}
	done := wire.PutDoneRequest{AccessKeyID: c.keyID, Ticket: ticket.Ticket, Bucket: request.Bucket, Key: request.Key, UploadID: ticket.UploadID, Metadata: metadata}
	if _, err := s.stage(ctx, w, ticket.URL, ticket.Headers, body); err != nil {
		done.Discard = true
		if _, discardErr := s.cfg.Control.FinishPut(context.WithoutCancel(ctx), done); discardErr != nil {
			log.Printf("s3 gateway: staged bytes of a refused put were not discarded: %v", discardErr)
		}
		writeError(w, r, err)
		return
	}
	accepted, err := s.cfg.Control.FinishPut(context.WithoutCancel(ctx), done)
	if err != nil {
		writeError(w, r, err)
		return
	}
	w.Header().Set("ETag", accepted.ETag)
	w.WriteHeader(http.StatusOK)
}

// stage streams body to the store link. It returns the store's ETag only when
// the whole body was read to its end, every digest matched, and the store said
// yes.
func (s *Server) stage(ctx context.Context, w http.ResponseWriter, link string, headers map[string]string, body *sigv4.Body) (string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	conn := http.NewResponseController(w)
	guarded := newStallReader(&holdLast{src: body}, s.cfg.WriteStall, conn, cancel)
	defer guarded.stop()
	// A read blocked on the client is freed by its read deadline, not by the context.
	deadline := time.AfterFunc(s.cfg.PutDeadline, func() {
		guarded.expire()
		_ = conn.SetReadDeadline(time.Now())
		cancel()
	})
	defer deadline.Stop()
	payload, err := stagedPayload(guarded, body.Length())
	if err != nil {
		return "", guarded.failure(err)
	}
	upstream, err := http.NewRequestWithContext(ctx, http.MethodPut, link, payload)
	if err != nil {
		return "", unavailable()
	}
	upstream.ContentLength = body.Length()
	for name, value := range headers {
		upstream.Header.Set(name, value)
	}
	resp, err := s.cfg.Store.Do(upstream)
	if err != nil {
		return "", guarded.failure(withoutLink(err))
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxControlReply))
	if resp.StatusCode != http.StatusOK {
		log.Printf("s3 gateway: the object store answered %d to a staged upload", resp.StatusCode)
		return "", unavailable()
	}
	if !guarded.finished() {
		return "", guarded.failure(errors.New("the body was not read to its end"))
	}
	return resp.Header.Get("ETag"), nil
}

// stagedPayload is what the store's request carries. An empty body is read to
// its end here, so the signature's digests are checked before the store is
// contacted, and is then sent as http.NoBody: a request whose body is set and
// whose length is zero is sent chunked, with no length, and the signed link
// pins Content-Length: 0.
func stagedPayload(guarded io.Reader, length int64) (io.Reader, error) {
	if length != 0 {
		return guarded, nil
	}
	if _, err := io.Copy(io.Discard, guarded); err != nil {
		return nil, err
	}
	return http.NoBody, nil
}

// stallReader reads a request body and cuts the transfer when it makes no
// progress for the stall time, in either direction: a client that stops
// sending has its read cut, and a store that stops taking bytes has its write
// cancelled. A transfer may take as long as it likes while it moves.
type stallReader struct {
	src     io.Reader
	stall   time.Duration
	timer   *time.Timer
	mu      sync.Mutex
	err     error
	eof     bool
	stalled bool
	expired bool
}

func newStallReader(src io.Reader, stall time.Duration, conn *http.ResponseController, cancel context.CancelFunc) *stallReader {
	reader := &stallReader{src: src, stall: stall}
	reader.timer = time.AfterFunc(stall, func() {
		reader.mu.Lock()
		reader.stalled = true
		reader.mu.Unlock()
		_ = conn.SetReadDeadline(time.Now())
		cancel()
	})
	return reader
}

func (s *stallReader) Read(p []byte) (int, error) {
	s.timer.Reset(s.stall)
	n, err := s.src.Read(p)
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case err == nil:
		s.timer.Reset(s.stall)
	case errors.Is(err, io.EOF):
		// Everything is sent; the store's answer is bounded by the client's header timeout.
		s.timer.Stop()
		s.eof = true
	default:
		s.err = err
	}
	return n, err
}

func (s *stallReader) stop() { s.timer.Stop() }

// expire records that the put ran out of its overall time.
func (s *stallReader) expire() {
	s.mu.Lock()
	s.expired = true
	s.mu.Unlock()
}

func (s *stallReader) finished() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.eof && s.err == nil
}

// failure is the S3 error for a stage that did not finish: the body's own
// verdict when it had one, a timeout when the transfer stalled, and otherwise
// the gateway's fault.
func (s *stallReader) failure(cause error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var verdict *sigv4.Error
	switch {
	case errors.As(s.err, &verdict):
		return verdict
	case s.stalled:
		return &sigv4.Error{Status: http.StatusBadRequest, Code: "RequestTimeout", Message: "the request body was not sent within the timeout period"}
	case s.expired:
		return &sigv4.Error{Status: http.StatusBadRequest, Code: "RequestTimeout", Message: "the request took longer than the gateway allows; send a larger object as a multipart upload"}
	}
	log.Printf("s3 gateway: stage to the object store: %v", cause)
	return unavailable()
}

func (s *Server) deleteObject(w http.ResponseWriter, r *http.Request, c caller, request s3op.Request) {
	err := s.cfg.Control.Delete(context.WithoutCancel(r.Context()), wire.DeleteRequest{AccessKeyID: c.keyID, Grant: c.grant, Bucket: request.Bucket, Key: request.Key})
	if err != nil {
		writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type deleteBody struct {
	XMLName xml.Name `xml:"Delete"`
	Quiet   bool     `xml:"Quiet"`
	Objects []struct {
		Key string `xml:"Key"`
	} `xml:"Object"`
}

type deleteResultXML struct {
	XMLName xml.Name       `xml:"DeleteResult"`
	Xmlns   string         `xml:"xmlns,attr"`
	Deleted []deletedXML   `xml:"Deleted"`
	Errors  []deleteErrXML `xml:"Error"`
}

type deletedXML struct {
	Key string `xml:"Key"`
}

type deleteErrXML struct {
	Key     string `xml:"Key"`
	Code    string `xml:"Code"`
	Message string `xml:"Message"`
}

func malformedDelete() *sigv4.Error {
	return &sigv4.Error{Status: http.StatusBadRequest, Code: codeMalformedXML, Message: "the delete request is not valid: name 1 to 1000 keys"}
}

// readStalling reads a small request body whole. It cuts the transfer when the client stops sending for the
// stall time, and when the whole body takes longer than DeleteBodyDeadline: the grant was issued before the body
// started and lasts shorter than that, so a slower body would be read in full and then refused.
func (s *Server) readStalling(w http.ResponseWriter, body *sigv4.Body) ([]byte, error) {
	conn := http.NewResponseController(w)
	guarded := newStallReader(body, s.cfg.WriteStall, conn, func() {
		// A small body has no upload to release when it stalls.
	})
	defer guarded.stop()
	deadline := time.AfterFunc(s.cfg.DeleteBodyDeadline, func() {
		guarded.expire()
		_ = conn.SetReadDeadline(time.Now())
	})
	defer deadline.Stop()
	raw, err := io.ReadAll(guarded)
	if err != nil {
		return nil, guarded.failure(err)
	}
	return raw, nil
}

// readDeleteBody reads and parses the keys through the signature's own checks.
// A client that stops sending is cut after the stall time, like a put's.
func (s *Server) readDeleteBody(w http.ResponseWriter, r *http.Request, c caller) (*deleteBody, error) {
	body, err := c.auth.Body(r)
	if err != nil {
		return nil, err
	}
	if body.Length() > maxDeleteBody {
		return nil, malformedDelete()
	}
	raw, err := s.readStalling(w, body)
	if err != nil {
		return nil, err
	}
	var parsed deleteBody
	if xml.Unmarshal(raw, &parsed) != nil || len(parsed.Objects) == 0 || len(parsed.Objects) > wire.MaxDeleteKeys {
		return nil, malformedDelete()
	}
	return &parsed, nil
}

func (s *Server) deleteObjects(w http.ResponseWriter, r *http.Request, c caller, bucketName string) {
	parsed, err := s.readDeleteBody(w, r, c)
	if err != nil {
		writeError(w, r, err)
		return
	}
	keys := make([]string, 0, len(parsed.Objects))
	for _, object := range parsed.Objects {
		keys = append(keys, object.Key)
	}
	reply, err := s.cfg.Control.DeleteMany(context.WithoutCancel(r.Context()), wire.DeleteManyRequest{AccessKeyID: c.keyID, Grant: c.grant, Bucket: bucketName, Keys: keys})
	if err != nil {
		writeError(w, r, err)
		return
	}
	result := deleteResultXML{Xmlns: s3Namespace, Deleted: []deletedXML{}, Errors: []deleteErrXML{}}
	for _, one := range reply.Results {
		switch {
		case one.Code != "":
			result.Errors = append(result.Errors, deleteErrXML{Key: one.Key, Code: one.Code, Message: one.Message})
		case !parsed.Quiet:
			result.Deleted = append(result.Deleted, deletedXML{Key: one.Key})
		}
	}
	writeXML(w, http.StatusOK, result)
}

// holdLast keeps the final byte of the body back until the source has reached
// its end and said it is whole, so the store is never handed a complete body
// that failed the signature's digests: it sees a body one byte short, and
// refuses it, instead of finishing an upload nobody will confirm.
type holdLast struct {
	src  io.Reader
	held byte
	has  bool
	done error
}

func (h *holdLast) Read(p []byte) (int, error) {
	if h.done != nil || len(p) == 0 {
		return 0, h.done
	}
	for {
		offset := 0
		if h.has {
			p[0], offset, h.has = h.held, 1, false
		}
		n, err := h.src.Read(p[offset:])
		total := offset + n
		switch {
		case errors.Is(err, io.EOF):
			h.done = io.EOF
			return total, io.EOF
		case err != nil:
			h.done = err
			return 0, err
		case total > 1:
			h.held, h.has = p[total-1], true
			return total - 1, nil
		case total == 1:
			h.held, h.has = p[0], true
		}
	}
}
