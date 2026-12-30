// Package s3gateway is the S3 endpoint (EXC-630, ADR 0044): it verifies
// SigV4 requests and answers them from the control plane, and streams object
// bytes from short-lived internal links. It holds no database, vault or store
// credentials; a compromised gateway can act only on requests it receives
// validly signed.
package s3gateway

import (
	"crypto/rand"
	"encoding/hex"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/clientaddr"
	"github.com/excalibase/provisioning-poc/internal/httplimit"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/s3op"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/sigv4"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/wire"
)

const (
	defaultInFlight = 256
	// perKeyShare is the fraction of InFlight one key may hold by default.
	perKeyShare = 8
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
	// PerKeyInFlight bounds requests one access key may have at once; 0
	// takes a fraction of InFlight, so one customer cannot take every slot.
	PerKeyInFlight int
	// WriteStall is how long a client may take to accept one chunk of a
	// response before the transfer is cut; 0 takes the default.
	WriteStall time.Duration
	// PutDeadline bounds how long one put may take in all, however steadily its
	// bytes move; 0 takes the default, which sits inside the put's ticket.
	PutDeadline time.Duration
	// DeleteBodyDeadline bounds how long a DeleteObjects or CompleteMultipartUpload body may take to arrive
	// in all; 0 takes the default, which sits inside the request's grant.
	DeleteBodyDeadline time.Duration
	Now                func() time.Time
}

// Server is the gateway's http.Handler.
type Server struct {
	cfg      Config
	verifier *sigv4.Verifier
	slots    chan struct{}
	keys     *keyCap
	// warnProxy limits the untrusted-forwarding warning to once.
	warnProxy sync.Once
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
	if cfg.PerKeyInFlight <= 0 {
		cfg.PerKeyInFlight = max(1, cfg.InFlight/perKeyShare)
	}
	if cfg.PutDeadline <= 0 {
		cfg.PutDeadline = defaultPutDeadline
	}
	if cfg.DeleteBodyDeadline <= 0 {
		cfg.DeleteBodyDeadline = defaultDeleteBodyDeadline
	}
	if cfg.WriteStall <= 0 {
		cfg.WriteStall = defaultWriteStall
	}
	return &Server{
		cfg:      cfg,
		verifier: &sigv4.Verifier{Authenticate: cfg.Control.Authenticate, Now: cfg.Now},
		slots:    make(chan struct{}, cfg.InFlight),
		keys:     newKeyCap(cfg.PerKeyInFlight),
	}
}

// HTTPServer wraps the handler with timeouts that bound the request line and
// headers but not the body: objects stream for as long as they take.
func (s *Server) HTTPServer(addr string) *http.Server {
	return &http.Server{
		Addr: addr, Handler: s, MaxHeaderBytes: httplimit.HeaderBytes,
		ReadHeaderTimeout: httplimit.HeaderTime, IdleTimeout: 2 * time.Minute,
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
	request, caller, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	release, ok := s.keys.acquire(caller.keyID)
	if !ok {
		writeError(w, r, slowDown("this access key has too many requests in flight; retry the request"))
		return
	}
	defer release()
	s.dispatch(w, r, request, caller)
}

// caller is a verified request's key, the grant the control plane gave for it
// and its query as it was signed.
type caller struct {
	keyID, grant string
	query        url.Values
	auth         *sigv4.Auth
}

func (c caller) bucketCall(op, bucket string) wire.BucketRequest {
	return wire.BucketRequest{AccessKeyID: c.keyID, Grant: c.grant, Op: op, Bucket: bucket}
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
func (s *Server) authenticate(w http.ResponseWriter, r *http.Request) (s3op.Request, caller, bool) {
	network := clientaddr.Network(clientaddr.Resolve(r, s.cfg.Trusted))
	s.noteForwardedFromUntrusted(r)
	counted, admitted := s.cfg.Failures.begin(r.Context(), network)
	if !admitted {
		writeError(w, r, slowDown("too many failed requests; slow down"))
		return s3op.Request{}, caller{}, false
	}
	auth, err := s.verifier.Verify(r)
	if err != nil {
		writeError(w, r, s.failedVerification(r, counted, err))
		return s3op.Request{}, caller{}, false
	}
	counted.succeeded(r.Context())
	grant, _ := auth.Principal.(string)
	query, err := sigv4.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeError(w, r, &sigv4.Error{Status: http.StatusBadRequest, Code: "InvalidRequest", Message: "the query string is not valid"})
		return s3op.Request{}, caller{}, false
	}
	request, err := s3op.Parse(r.Method, r.URL.Path, query)
	if err != nil {
		writeError(w, r, err)
		return s3op.Request{}, caller{}, false
	}
	return request, caller{keyID: auth.AccessKeyID, grant: grant, query: query, auth: auth}, true
}

// failedVerification settles the budgets for a request whose signature was
// not accepted. A failure that is not the signature's fault gives the network
// hit back; a bad signature spends the claimed key's budget, and once that is
// gone it is answered as slowed down.
func (s *Server) failedVerification(r *http.Request, counted *attempt, err error) error {
	if !isAuthFailure(err) {
		counted.succeeded(r.Context())
		return err
	}
	if !counted.keyFailed(r.Context(), claimedKeyID(r)) {
		return slowDown("too many failed requests; slow down")
	}
	return err
}

// noteForwardedFromUntrusted says, once, that a forwarded-for header arrived
// from a peer that is not a trusted proxy: behind a load balancer that means
// TRUSTED_PROXIES is wrong, and every client shares the balancer's network
// budget.
func (s *Server) noteForwardedFromUntrusted(r *http.Request) {
	if r.Header.Get("X-Forwarded-For") == "" || clientaddr.Resolve(r, s.cfg.Trusted) != clientaddr.Resolve(r, nil) {
		return
	}
	s.warnProxy.Do(func() {
		log.Printf("s3 gateway: X-Forwarded-For arrived from %s, which is not a trusted proxy; if it is a load balancer, set TRUSTED_PROXIES, or every client shares its failure budget", clientaddr.Resolve(r, nil))
	})
}

func (s *Server) dispatch(w http.ResponseWriter, r *http.Request, request s3op.Request, c caller) {
	switch request.Kind {
	case s3op.ListBuckets:
		s.listBuckets(w, r, c)
	case s3op.HeadBucket:
		s.headBucket(w, r, c, request.Bucket)
	case s3op.BucketLocation:
		s.bucketLocation(w, r, c, request.Bucket)
	case s3op.ListObjects:
		s.listObjects(w, r, c, request.Bucket)
	case s3op.GetObject, s3op.HeadObject:
		s.getObject(w, r, c, request)
	case s3op.PutObject:
		s.putObject(w, r, c, request)
	case s3op.DeleteObject:
		s.deleteObject(w, r, c, request)
	case s3op.DeleteObjects:
		s.deleteObjects(w, r, c, request.Bucket)
	case s3op.CreateMultipart, s3op.UploadPart, s3op.CompleteMultipart, s3op.AbortMultipart, s3op.ListParts:
		s.multipart(w, r, c, request)
	default:
		writeError(w, r, &sigv4.Error{Status: http.StatusNotImplemented, Code: "NotImplemented", Message: "this operation is not supported"})
	}
}
