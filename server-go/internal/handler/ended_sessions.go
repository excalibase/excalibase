package handler

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/excalibase/provisioning-poc/internal/revokedkeys"
)

const (
	// maxEndedSessions is the most ids one call may carry; the caller batches.
	maxEndedSessions     = 1000
	maxEndedSessionsBody = 64 << 10
	// maxEndedFor is the longest a row is kept, whatever time is asked for.
	maxEndedFor      = 24 * time.Hour
	uuidLength       = 36
	notEndedSessions = "the request is not the expected JSON"
)

var endedProjectID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

type endedSessionsRequest struct {
	ProjectID  string    `json:"projectId"`
	SessionIDs []string  `json:"sessionIds"`
	ExpiresAt  time.Time `json:"expiresAt"`
}

// EndSessions takes the app sign-ins the auth service has ended (EXC-1325). After
// any answer but 204 the caller asks again; the same ids twice are no harm.
func EndSessions(list *revokedkeys.List) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		request, status, refusal := readEndedSessions(w, r, time.Now())
		if refusal != "" {
			httpError(w, refusal, status)
			return
		}
		if err := list.EndSessions(r.Context(), request.ProjectID, request.SessionIDs, request.ExpiresAt); err != nil {
			log.Printf("ERROR: %d ended sessions of project %s are not listed: %v", len(request.SessionIDs), request.ProjectID, err)
			httpError(w, "the ended sessions cannot be listed", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// readEndedSessions is the checked request, with the ids in one spelling and the
// time capped, or the status and fixed words to refuse it with.
func readEndedSessions(w http.ResponseWriter, r *http.Request, now time.Time) (endedSessionsRequest, int, string) {
	var request endedSessionsRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxEndedSessionsBody))
	if err := decoder.Decode(&request); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return request, http.StatusRequestEntityTooLarge, "the request is too large"
		}
		return request, http.StatusBadRequest, notEndedSessions
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return request, http.StatusBadRequest, notEndedSessions
	}
	switch {
	case !endedProjectID.MatchString(request.ProjectID):
		return request, http.StatusBadRequest, "projectId is missing or not a project id"
	case request.SessionIDs == nil || len(request.SessionIDs) > maxEndedSessions:
		return request, http.StatusBadRequest, "sessionIds must be a list of at most 1000 ids"
	case !request.ExpiresAt.After(now):
		return request, http.StatusBadRequest, "expiresAt must be a time to come"
	}
	ids := make([]string, len(request.SessionIDs))
	for i, raw := range request.SessionIDs {
		id, err := uuid.Parse(raw)
		if err != nil || len(raw) != uuidLength {
			return request, http.StatusBadRequest, "every session id must be a UUID"
		}
		ids[i] = id.String()
	}
	slices.Sort(ids)
	request.SessionIDs = slices.Compact(ids)
	if latest := now.Add(maxEndedFor); request.ExpiresAt.After(latest) {
		request.ExpiresAt = latest
	}
	return request, 0, ""
}
