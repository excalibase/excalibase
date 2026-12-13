package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/sshtunnel"
	"github.com/go-chi/chi/v5"
)

// The SSH bastion's calls (EXC-966). Each route admits a service token that
// holds exactly that route's capability: a token that may recheck cannot open.
const (
	SSHBastionAuthorizePath = "/internal/ssh/authorize"
	SSHBastionRecheckPath   = "/internal/ssh/recheck"
	SSHBastionReportPath    = "/internal/ssh/report"
	// SSHBastionEventsPath is the long-poll the bastion holds open for closures
	// pushed to it; the same capability as the recheck.
	SSHBastionEventsPath = "/internal/ssh/events"
)

// maxBastionBodyBytes bounds one call; a full report of 1000 closes and 1000
// events fits well inside it.
const maxBastionBodyBytes = 512 << 10

// maxAuthorizeBodyBytes bounds one open: a key id, a host of at most 255
// bytes, a port and an address.
const maxAuthorizeBodyBytes = 4 << 10

const (
	errBodyBastionCall    = `{"error":"the call is not valid"}`
	errBodyBastionOffline = `{"error":"try again"}`
)

type sshBastion interface {
	Open(ctx context.Context, req service.SSHAuthorizeRequest) sshtunnel.Opened
	Recheck(ctx context.Context, ids []string) ([]string, error)
	Report(ctx context.Context, report sshtunnel.Report) (int, error)
}

// sshEventSource holds a poll until a closure is pushed or the wait ends.
type sshEventSource interface {
	Wait(ctx context.Context, after string, maxWait time.Duration) (sshtunnel.Batch, error)
}

// maxCursorBytes bounds the cursor a poll names.
const maxCursorBytes = 64

// SSHBastionHandler answers the bastion.
type SSHBastionHandler struct {
	bastion sshBastion
	events  sshEventSource
	maxWait time.Duration
}

// NewSSHBastionHandler answers from bastion.

// sshCursorParam names the query parameter that carries a long-poll cursor.
const sshCursorParam = "after"

func NewSSHBastionHandler(bastion sshBastion) *SSHBastionHandler {
	return &SSHBastionHandler{bastion: bastion}
}

// WithEvents also serves the long-poll, holding each poll for at most maxWait.
func (h *SSHBastionHandler) WithEvents(events sshEventSource, maxWait time.Duration) *SSHBastionHandler {
	return &SSHBastionHandler{bastion: h.bastion, events: events, maxWait: maxWait}
}

// Routes mounts the calls, each behind its own capability.
func (h *SSHBastionHandler) Routes(r chi.Router) {
	r.With(bastionGate(middleware.SSHBastionAuthorizeCapability())).Post(SSHBastionAuthorizePath, h.authorize)
	r.With(bastionGate(middleware.SSHBastionRecheckCapability())).Post(SSHBastionRecheckPath, h.recheck)
	r.With(bastionGate(middleware.SSHBastionReportCapability())).Post(SSHBastionReportPath, h.report)
	if h.events != nil {
		r.With(bastionGate(middleware.SSHBastionRecheckCapability())).Get(SSHBastionEventsPath, h.pollEvents)
	}
}

// bastionGate admits a service token granted want, and nobody else.
func bastionGate(want auth.Capability) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return auth.RequireAuth(middleware.RequireCapability(want)(next))
	}
}

type authorizeCall struct {
	KeyID    string `json:"keyId"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	ClientIP string `json:"clientIp"`
}

type authorizeAnswer struct {
	Allow        bool   `json:"allow"`
	Reason       string `json:"reason,omitempty"`
	SessionID    string `json:"sessionId,omitempty"`
	ProjectID    string `json:"projectId,omitempty"`
	Engine       string `json:"engine,omitempty"`
	InternalHost string `json:"internalHost,omitempty"`
	InternalPort int    `json:"internalPort,omitempty"`
	KeyID        string `json:"keyId,omitempty"`
	UserID       string `json:"userId,omitempty"`
}

func (h *SSHBastionHandler) authorize(w http.ResponseWriter, r *http.Request) {
	var call authorizeCall
	if !decodeBastionCall(w, r, maxAuthorizeBodyBytes, &call) {
		return
	}
	opened := h.bastion.Open(r.Context(), service.SSHAuthorizeRequest{KeyID: call.KeyID, Host: call.Host, Port: call.Port, ClientIP: call.ClientIP})
	writeJSON(w, answerFor(opened))
}

// answerFor carries the address and ids only on an allow; a refusal is its reason alone.
func answerFor(opened sshtunnel.Opened) authorizeAnswer {
	if !opened.Allow {
		return authorizeAnswer{Reason: string(opened.Reason)}
	}
	return authorizeAnswer{Allow: true, SessionID: opened.SessionID, ProjectID: opened.ProjectID, Engine: string(opened.Engine),
		InternalHost: opened.InternalHost, InternalPort: opened.InternalPort, KeyID: opened.KeyID, UserID: opened.UserID}
}

type recheckCall struct {
	SessionIDs []string `json:"sessionIds"`
}

type recheckAnswer struct {
	Close []string `json:"close"`
}

func (h *SSHBastionHandler) recheck(w http.ResponseWriter, r *http.Request) {
	var call recheckCall
	if !decodeBastionCall(w, r, maxBastionBodyBytes, &call) {
		return
	}
	closeIDs, err := h.bastion.Recheck(r.Context(), call.SessionIDs)
	if err != nil {
		writeBastionFailure(w, err, sshtunnel.ErrBadRecheck)
		return
	}
	if closeIDs == nil {
		closeIDs = []string{}
	}
	writeJSON(w, recheckAnswer{Close: closeIDs})
}

type eventsAnswer struct {
	Close  []string `json:"close"`
	Cursor string   `json:"cursor"`
	Resync bool     `json:"resync"`
}

// pollEvents holds the call until a closure is pushed. The bastion names the
// wait it can afford; the server never holds longer than its own limit.
func (h *SSHBastionHandler) pollEvents(w http.ResponseWriter, r *http.Request) {
	after := r.URL.Query().Get(sshCursorParam)
	if len(after) > maxCursorBytes {
		writeRawJSON(w, http.StatusBadRequest, errBodyBastionCall)
		return
	}
	batch, err := h.events.Wait(r.Context(), after, h.waitFor(r.URL.Query().Get("wait")))
	if err != nil {
		log.Printf("WARN: ssh bastion events: %v", err)
		writeRawJSON(w, http.StatusServiceUnavailable, errBodyBastionOffline)
		return
	}
	if batch.Close == nil {
		batch.Close = []string{}
	}
	writeJSON(w, eventsAnswer{Close: batch.Close, Cursor: batch.Cursor, Resync: batch.Resync})
}

// waitFor is the asked number of seconds, or the server's limit when it is
// missing, malformed, negative or longer than the limit.
func (h *SSHBastionHandler) waitFor(asked string) time.Duration {
	seconds, err := strconv.Atoi(asked)
	if err != nil || seconds < 0 || time.Duration(seconds)*time.Second > h.maxWait {
		return h.maxWait
	}
	return time.Duration(seconds) * time.Second
}

type closeCall struct {
	SessionID string `json:"sessionId"`
	BytesIn   int64  `json:"bytesIn"`
	BytesOut  int64  `json:"bytesOut"`
	Reason    string `json:"reason"`
}

type eventCall struct {
	At          time.Time `json:"at"`
	Outcome     string    `json:"outcome"`
	Reason      string    `json:"reason"`
	KeyID       string    `json:"keyId"`
	Fingerprint string    `json:"fingerprint"`
	ClientIP    string    `json:"clientIp"`
	Count       int       `json:"count"`
}

type reportCall struct {
	Closes []closeCall `json:"closes"`
	Events []eventCall `json:"events"`
}

type reportAnswer struct {
	Dropped int `json:"dropped"`
}

func (h *SSHBastionHandler) report(w http.ResponseWriter, r *http.Request) {
	var call reportCall
	if !decodeBastionCall(w, r, maxBastionBodyBytes, &call) {
		return
	}
	dropped, err := h.bastion.Report(r.Context(), call.toReport())
	if err != nil {
		writeBastionFailure(w, err, sshtunnel.ErrBadReport)
		return
	}
	writeJSON(w, reportAnswer{Dropped: dropped})
}

func (c reportCall) toReport() sshtunnel.Report {
	report := sshtunnel.Report{Closes: make([]sshtunnel.Close, len(c.Closes)), Events: make([]sshtunnel.AuthEvent, len(c.Events))}
	for i, closed := range c.Closes {
		report.Closes[i] = sshtunnel.Close{SessionID: closed.SessionID, BytesIn: closed.BytesIn, BytesOut: closed.BytesOut, Reason: closed.Reason}
	}
	for i, event := range c.Events {
		report.Events[i] = sshtunnel.AuthEvent{At: event.At, Outcome: event.Outcome, Reason: event.Reason, KeyID: event.KeyID,
			Fingerprint: event.Fingerprint, ClientIP: event.ClientIP, Count: event.Count}
	}
	return report
}

// decodeBastionCall reads one bounded JSON object with no unknown field.
func decodeBastionCall(w http.ResponseWriter, r *http.Request, limit int64, into any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		writeRawJSON(w, http.StatusBadRequest, errBodyBastionCall)
		return false
	}
	return true
}

// writeBastionFailure answers a malformed call 400 and anything else 503,
// which the bastion treats as the control plane being away.
func writeBastionFailure(w http.ResponseWriter, err, malformed error) {
	if errors.Is(err, malformed) {
		writeRawJSON(w, http.StatusBadRequest, errBodyBastionCall)
		return
	}
	log.Printf("ERROR: ssh bastion call: %v", err)
	writeRawJSON(w, http.StatusServiceUnavailable, errBodyBastionOffline)
}

func writeRawJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set(hdrContentType, mimeJSON)
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}
