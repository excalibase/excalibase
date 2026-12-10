package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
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

// SSHBastionHandler answers the bastion.
type SSHBastionHandler struct{ bastion sshBastion }

// NewSSHBastionHandler answers from bastion.
func NewSSHBastionHandler(bastion sshBastion) *SSHBastionHandler {
	return &SSHBastionHandler{bastion: bastion}
}

// Routes mounts the three calls, each behind its own capability.
func (h *SSHBastionHandler) Routes(r chi.Router) {
	r.With(bastionGate(middleware.SSHBastionAuthorizeCapability())).Post(SSHBastionAuthorizePath, h.authorize)
	r.With(bastionGate(middleware.SSHBastionRecheckCapability())).Post(SSHBastionRecheckPath, h.recheck)
	r.With(bastionGate(middleware.SSHBastionReportCapability())).Post(SSHBastionReportPath, h.report)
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
