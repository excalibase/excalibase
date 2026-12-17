package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/credits"
)

const (
	bulkRequestLimit = 8192
	bulkBasePath     = "/console/credits/bulk-grants"
)

// bulkRoutes mounts the bulk grant under /api/admin: the audience preview and the campaign list read, and
// the run gives credit away, so it asks for a current two-step code.
func (h *CreditsHandler) bulkRoutes(r chi.Router, gate func(http.Handler) http.Handler) {
	guard := r.With(gate, auth.RequirePermission(auth.PermManageOrgs), requireSession)
	guard.Post(bulkBasePath+"/preview", h.BulkPreview)
	guard.Post(bulkBasePath, h.BulkCreate)
	guard.Get(bulkBasePath, h.BulkList)
}

type bulkPreviewBody struct {
	Filter   credits.BulkFilter `json:"filter"`
	Campaign string             `json:"campaign"`
}

type bulkPreviewReply struct {
	Count     int               `json:"count"`
	Rows      []credits.BulkRow `json:"rows"`
	Truncated bool              `json:"truncated"`
}

// BulkPreview counts the orgs a filter reaches and lists the first of them; it changes nothing.
func (h *CreditsHandler) BulkPreview(w http.ResponseWriter, r *http.Request) {
	var body bulkPreviewBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, bulkRequestLimit)).Decode(&body); err != nil {
		httpError(w, errInvalidRequest, http.StatusBadRequest)
		return
	}
	audience, err := h.service.BulkPreview(r.Context(), body.Filter, body.Campaign)
	if err != nil {
		bulkFailure(w, err)
		return
	}
	writeJSON(w, bulkPreviewReply{Count: audience.Count, Rows: audience.Rows, Truncated: audience.Count > len(audience.Rows)})
}

type bulkCreateBody struct {
	Filter      credits.BulkFilter `json:"filter"`
	AmountCents int64              `json:"amountCents"`
	Reason      string             `json:"reason"`
	Campaign    string             `json:"campaign"`
	StepUpCode  string             `json:"stepUpCode"`
}

// BulkCreate runs a campaign: one grant to every org the filter reaches, once each. The request is
// checked before the two-step code is looked at, so a mistake does not spend the code.
func (h *CreditsHandler) BulkCreate(w http.ResponseWriter, r *http.Request) {
	var body bulkCreateBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, bulkRequestLimit)).Decode(&body); err != nil {
		httpError(w, errInvalidRequest, http.StatusBadRequest)
		return
	}
	user := auth.GetUser(r.Context())
	request := credits.BulkRequest{
		Filter: body.Filter, AmountCents: body.AmountCents, Reason: body.Reason, Campaign: body.Campaign, IPAddress: clientIP(r),
	}
	if user != nil {
		request.ActorID = user.ID
	}
	if err := h.service.CheckBulk(request); err != nil {
		bulkFailure(w, err)
		return
	}
	if !h.requireStepUp(w, r, user, body.StepUpCode) {
		return
	}
	progress, err := h.service.BulkCreate(r.Context(), request)
	if err != nil {
		bulkFailure(w, err)
		return
	}
	writeJSON(w, progress)
}

// BulkList lists the campaigns with what each has reached.
func (h *CreditsHandler) BulkList(w http.ResponseWriter, r *http.Request) {
	list, err := h.service.BulkCampaigns(r.Context())
	if err != nil {
		creditsFailure(w, "list the bulk grants", err)
		return
	}
	writeJSON(w, map[string]any{"campaigns": list})
}

func bulkFailure(w http.ResponseWriter, err error) {
	switch {
	case credits.IsBulkInputError(err):
		httpError(w, strings.TrimPrefix(err.Error(), creditsErrorPrefix), http.StatusBadRequest)
	case errors.Is(err, credits.ErrCampaignConflict):
		httpError(w, strings.TrimPrefix(err.Error(), creditsErrorPrefix), http.StatusConflict)
	default:
		creditsFailure(w, "run the bulk grant", err)
	}
}
