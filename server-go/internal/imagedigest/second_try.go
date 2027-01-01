package imagedigest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/publicaddr"
)

// LongestAnswer bounds all questions about one image. It stays under the time a deploy waits for the one
// before it, which holds the app while its registry is asked.
const LongestAnswer = 28 * time.Second

// patience is how long each try of one request may take, and the wait before the next. A registry that is
// always slow gets longer the second time.
type patience struct {
	tries []time.Duration
	pause time.Duration
	total time.Duration
}

var registryPatience = patience{tries: []time.Duration{10 * time.Second, 15 * time.Second, 15 * time.Second}, pause: time.Second, total: LongestAnswer}

// secondTry asks a registry again when it did not answer or failed (5xx), never when it refused.
type secondTry struct {
	next http.RoundTripper
	patience
}

// withSecondTry is client with every request, redirects and tokens included, tried as often as p allows.
func withSecondTry(client *http.Client, p patience) *http.Client {
	patient := *client
	next := client.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	patient.Transport, patient.Timeout = &secondTry{next: next, patience: p}, p.total
	return &patient
}

func (s *secondTry) RoundTrip(req *http.Request) (*http.Response, error) {
	for try := 0; ; try++ {
		answer, err := s.once(req, s.tries[try])
		if try == len(s.tries)-1 || !worthAnother(answer, err) {
			return answer, err
		}
		select {
		case <-req.Context().Done():
			return answer, err
		case <-time.After(s.pause << try):
		}
	}
}

// once reads the whole answer within limit: a registry that stops in the middle of one did not answer either.
func (s *secondTry) once(req *http.Request, limit time.Duration) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(req.Context(), limit)
	defer cancel()
	attempt := req.Clone(ctx)
	if req.GetBody != nil {
		body, err := req.GetBody()
		if err != nil {
			return nil, err
		}
		attempt.Body = body
	}
	answer, err := s.next.RoundTrip(attempt)
	if err != nil {
		return nil, err
	}
	defer answer.Body.Close()
	// One byte over what is accepted is enough to see that it is too long.
	body, err := io.ReadAll(io.LimitReader(answer.Body, maxImageDocument+1))
	if err != nil {
		return nil, err
	}
	answer.Body = io.NopCloser(bytes.NewReader(body))
	return answer, nil
}

func worthAnother(answer *http.Response, err error) bool {
	if err == nil {
		return answer.StatusCode >= http.StatusInternalServerError
	}
	return !unknownHost(err) && !errors.Is(err, publicaddr.ErrInternalAddress)
}

func unknownHost(err error) bool {
	var name *net.DNSError
	return errors.As(err, &name) && name.IsNotFound
}
