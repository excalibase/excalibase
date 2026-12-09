// Package s3gateway is the S3 endpoint (EXC-630, ADR 0044): it verifies
// SigV4 requests and answers them from the control plane, and streams object
// bytes from short-lived internal links. It holds no database, vault or store
// credentials; a compromised gateway can act only on requests it receives
// validly signed.
package s3gateway

import (
	"crypto/rand"
	"encoding/hex"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/clientaddr"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/s3op"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/sigv4"
)

const (
	defaultInFlight = 256
	headerLimit     = 64 << 10
)

// Config is what a Server needs.
type Config struct {
	Control Control
	// PublicHost is the host clients reach the gateway on. Requests on a
	// subdomain of it are virtual-host style, which is not supported.
	PublicHost string
	// Trusted are the proxies whose X-Forwarded-For is believed.
	Trusted  []*net.IPNet
	Failures *Failures
	// Store reads object bytes from the internal links.
	Store *http.Client
	// InFlight bounds requests being served at once; 0 takes the default.
	InFlight int
	Now      func() time.Time
}

// Server is the gateway's http.Handler.
type Server struct {
	cfg      Config
	verifier *sigv4.Verifier
	slots    chan struct{}
}

// New returns a Server; it panics on a Config with no Control, Failures or
// Store, which is a wiring mistake and not a policy.
func New(cfg Config) *Server {
	if cfg.Control == nil || cfg.Failures == nil || cfg.Store == nil {
		panic("s3gateway: Control, Failures and Store are required")
	}
	if cfg.InFlight <= 0 {
		cfg.InFlight = defaultInFlight
	}
	return &Server{
		cfg:      cfg,
		verifier: &sigv4.Verifier{Authenticate: cfg.Control.Authenticate, Now: cfg.Now},
		slots:    make(chan struct{}, cfg.InFlight),
	}
}

// HTTPServer wraps the handler with timeouts that bound the request line and
// headers but not the body: objects stream for as long as they take.
func (s *Server) HTTPServer(addr string) *http.Server {
	return &http.Server{
		Addr: addr, Handler: s, MaxHeaderBytes: headerLimit,
		ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute,
	}
}

func requestID() string {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	return strings.ToUpper(hex.EncodeToString(raw[:]))
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Amz-Request-Id", requestID())
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		writeError(w, r, slowDown("the gateway is busy; retry the request"))
		return
	}
	if s.virtualHosted(r) {
		writeError(w, r, &sigv4.Error{Status: http.StatusBadRequest, Code: "InvalidRequest", Message: "virtual-host style addressing is not supported; use path style"})
		return
	}
	request, auth, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	s.dispatch(w, r, request, auth.AccessKeyID, auth)
}

// virtualHosted is a request addressed to <bucket>.<public host>.
func (s *Server) virtualHosted(r *http.Request) bool {
	if s.cfg.PublicHost == "" {
		return false
	}
	host := strings.ToLower(r.Host)
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	return strings.HasSuffix(host, "."+strings.ToLower(s.cfg.PublicHost))
}

// authenticate counts the request against the failure budgets, verifies its
// signature through the control plane and reads what it asks for from the
// signed path. It answers the error itself and returns ok=false.
func (s *Server) authenticate(w http.ResponseWriter, r *http.Request) (s3op.Request, *sigv4.Auth, bool) {
	network := clientaddr.Network(clientaddr.Resolve(r, s.cfg.Trusted))
	counted, admitted := s.cfg.Failures.begin(r.Context(), network, claimedKeyID(r))
	if !admitted {
		writeError(w, r, slowDown("too many failed requests; slow down"))
		return s3op.Request{}, nil, false
	}
	auth, err := s.verifier.Verify(r)
	if err != nil {
		if !isAuthFailure(err) {
			counted.succeeded(r.Context())
		}
		writeError(w, r, err)
		return s3op.Request{}, nil, false
	}
	counted.succeeded(r.Context())
	request, err := s3op.Parse(r.Method, r.URL.Path, r.URL.Query())
	if err != nil {
		writeError(w, r, err)
		return s3op.Request{}, nil, false
	}
	return request, auth, true
}

func (s *Server) dispatch(w http.ResponseWriter, r *http.Request, request s3op.Request, keyID string, _ *sigv4.Auth) {
	switch request.Kind {
	case s3op.ListBuckets:
		s.listBuckets(w, r, keyID)
	case s3op.HeadBucket:
		s.headBucket(w, r, keyID, request.Bucket)
	case s3op.BucketLocation:
		s.bucketLocation(w, r, keyID, request.Bucket)
	case s3op.ListObjects:
		s.listObjects(w, r, keyID, request.Bucket)
	case s3op.GetObject, s3op.HeadObject:
		s.getObject(w, r, keyID, request)
	default:
		writeError(w, r, &sigv4.Error{Status: http.StatusNotImplemented, Code: "NotImplemented", Message: "this operation is not supported"})
	}
}
