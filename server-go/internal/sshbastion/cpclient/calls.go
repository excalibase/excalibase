package cpclient

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"time"

	"github.com/excalibase/provisioning-poc/internal/sshbastion"
)

// sessionIDShape is the id the control plane makes for a session.
var sessionIDShape = regexp.MustCompile(`^sshs_[0-9a-f]{32}$`)

type authorizeCall struct {
	KeyID    string `json:"keyId"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	ClientIP string `json:"clientIp"`
}

type authorizeAnswer struct {
	Allow        bool   `json:"allow"`
	Reason       string `json:"reason"`
	SessionID    string `json:"sessionId"`
	ProjectID    string `json:"projectId"`
	Engine       string `json:"engine"`
	InternalHost string `json:"internalHost"`
	InternalPort int    `json:"internalPort"`
	KeyID        string `json:"keyId"`
	UserID       string `json:"userId"`
}

// Authorize asks about one open. A refusal is a grant with its reason; any
// failure is an error, which the bastion refuses the open on.
func (c *Client) Authorize(ctx context.Context, req sshbastion.AuthorizeRequest) (sshbastion.Grant, error) {
	var answer authorizeAnswer
	call := authorizeCall{KeyID: req.KeyID, Host: req.Host, Port: req.Port, ClientIP: req.ClientIP}
	if err := c.call(ctx, http.MethodPost, pathAuthorize, nil, call, maxAuthorizeReply, &answer); err != nil {
		return sshbastion.Grant{}, err
	}
	if !answer.Allow {
		return sshbastion.Grant{Reason: answer.Reason}, nil
	}
	if answer.KeyID != req.KeyID {
		// The row was written for this allow, so its session id stays for the
		// release; with no address the bastion cannot use it.
		c.logger.Error("control plane allowed an open for another key; refused")
		return sshbastion.Grant{Allow: true, SessionID: answer.SessionID, Reason: "key_mismatch"}, nil
	}
	return sshbastion.Grant{Allow: true, SessionID: answer.SessionID, UserID: answer.UserID, ProjectID: answer.ProjectID,
		Engine: answer.Engine, InternalHost: answer.InternalHost, InternalPort: answer.InternalPort}, nil
}

type recheckCall struct {
	SessionIDs []string `json:"sessionIds"`
}

type recheckAnswer struct {
	Close *[]string `json:"close"`
}

// Recheck asks about live sessions and returns the ids to close. An answer
// without its close list, or with an id the control plane never makes, is an
// error: a missed recheck.
func (c *Client) Recheck(ctx context.Context, sessionIDs []string) ([]string, error) {
	var answer recheckAnswer
	if err := c.call(ctx, http.MethodPost, pathRecheck, nil, recheckCall{SessionIDs: sessionIDs}, maxRecheckReply, &answer); err != nil {
		return nil, err
	}
	if answer.Close == nil {
		return nil, fmt.Errorf("recheck: %w", errBadAnswer)
	}
	for _, id := range *answer.Close {
		if !sessionIDShape.MatchString(id) {
			return nil, fmt.Errorf("recheck: %w", errBadAnswer)
		}
	}
	return *answer.Close, nil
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

// reportCall is one report: closes and events travel the same route, each
// call carrying one kind and an empty list of the other.
type reportCall struct {
	Closes []closeCall `json:"closes"`
	Events []eventCall `json:"events"`
}

type reportAnswer struct {
	Dropped *int `json:"dropped"`
}

// SendCloses reports closed sessions with their byte counts.
func (c *Client) SendCloses(ctx context.Context, closes []sshbastion.CloseReport) error {
	call := reportCall{Closes: make([]closeCall, len(closes)), Events: []eventCall{}}
	for i, closed := range closes {
		call.Closes[i] = closeCall{SessionID: closed.SessionID, BytesIn: closed.BytesIn, BytesOut: closed.BytesOut, Reason: closed.Reason}
	}
	return c.report(ctx, call)
}

// SendEvents reports failed logins and churn suspensions.
func (c *Client) SendEvents(ctx context.Context, events []sshbastion.EventReport) error {
	call := reportCall{Closes: []closeCall{}, Events: make([]eventCall, len(events))}
	for i, event := range events {
		call.Events[i] = eventCall{At: event.At.UTC(), Outcome: event.Outcome, Reason: event.Reason, KeyID: event.KeyID,
			Fingerprint: event.Fingerprint, ClientIP: event.ClientIP, Count: event.Count}
	}
	return c.report(ctx, call)
}

// report sends one report; an answer without its dropped count is an error.
func (c *Client) report(ctx context.Context, call reportCall) error {
	var answer reportAnswer
	if err := c.call(ctx, http.MethodPost, pathReport, nil, call, maxReportReply, &answer); err != nil {
		return err
	}
	if answer.Dropped == nil {
		return fmt.Errorf("report: %w", errBadAnswer)
	}
	return nil
}
