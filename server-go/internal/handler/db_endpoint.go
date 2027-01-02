package handler

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/domain"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

// The public database endpoint API (EXC-410). One GET to see what the
// project has and what each TLS choice would look like, one PUT to change
// either setting. Public reach is opt-in and off until this PUT says
// otherwise; turning it off here deletes the Service, so the port stops
// answering.

// errDBEndpointNotConfigured is returned when no endpoint service is wired —
// the API fails closed rather than pretending a setting was saved.
const errDBEndpointNotConfigured = "public database endpoints are not configured"

// DBEndpointAPI is the slice of the endpoint service this handler uses.
type DBEndpointAPI interface {
	Describe(ctx context.Context, projectID string) (service.DBEndpointView, error)
	SetPublic(ctx context.Context, projectID string, public bool) (service.DBEndpointView, error)
	SetRequireTLS(ctx context.Context, projectID string, requireTLS bool) (service.DBEndpointView, error)
}

// SetDBEndpointService wires the public database endpoint (EXC-410).
func (h *ProvisioningHandler) SetDBEndpointService(api DBEndpointAPI) {
	h.dbEndpoints = api
}

// dbEndpointConnectionStrings is both connection strings for the endpoint.
// Both are always present: a customer deciding whether to require TLS should
// see exactly what each choice costs them, not be told about the one they
// already have.
type dbEndpointConnectionStrings struct {
	RequireTLS     string `json:"requireTls"`
	AllowPlaintext string `json:"allowPlaintext"`
	// The Mongo string, present only for a DocumentDB project (EXC-409). TLS
	// is spelled tls=true rather than sslmode=, because that is what a
	// MongoDB driver takes; a client handed libpq's spelling rejects it.
	// Absent, not empty, for every other project: a caller must be able to
	// tell "there is no Mongo endpoint" from "there is one I was not told
	// how to reach". There is no plaintext one: the gateway takes TLS only.
	MongoRequireTLS string `json:"mongoRequireTls,omitempty"`
}

// dbEndpointInternal is the in-cluster endpoint, which exists for every
// project and needs no public port at all. An app hosted on this platform
// beside the database should connect here.
type dbEndpointInternal struct {
	Host             string `json:"host"`
	Port             int    `json:"port"`
	ConnectionString string `json:"connectionString"`
	// The gateway a DocumentDB project serves the MongoDB wire protocol
	// from. It is reported whether or not the project publishes publicly:
	// an app this platform hosts beside the database reaches it inside the
	// cluster with no public port at all.
	MongoHost             string `json:"mongoHost,omitempty"`
	MongoPort             int    `json:"mongoPort,omitempty"`
	MongoConnectionString string `json:"mongoConnectionString,omitempty"`
}

// dbEndpointResponse is the wire shape of GET/PUT
// /api/projects/{projectId}/db-endpoint.
//
//	publicEnabled  the customer's choice; false means no Service exists
//	available      observation: whether the port is answering right now.
//	               False while the project is paused, deleting or restoring
//	port           0 when the project holds none
//	caCertificate  the cluster CA, so sslmode=verify-full works. Present
//	               only while the endpoint is actually up
type dbEndpointResponse struct {
	ProjectID string `json:"projectId"`
	// publicOffered is false on an installation with no public database
	// ports: only the in-cluster half and the CA are described.
	PublicOffered     bool                        `json:"publicOffered"`
	PublicEnabled     bool                        `json:"publicEnabled"`
	Available         bool                        `json:"available"`
	Host              string                      `json:"host"`
	Port              int                         `json:"port"`
	RequireTLS        bool                        `json:"requireTls"`
	Database          string                      `json:"database"`
	Username          string                      `json:"username"`
	ConnectionStrings dbEndpointConnectionStrings `json:"connectionStrings"`
	CACertificate     string                      `json:"caCertificate"`
	// Internal is the cluster address, for platform admins only: an app hosted
	// on the platform refers to the database in a variable and needs no address (EXC-759).
	Internal *dbEndpointInternal `json:"internal,omitempty"`
	// mongoPort is the public port a MongoDB client dials and
	// mongoAvailable whether the gateway behind it is serving right now —
	// which it is not while the container is still starting, even though
	// the Service exists and Postgres is already answering. Both are absent
	// for a project that is not a published DocumentDB project.
	MongoPort      int   `json:"mongoPort,omitempty"`
	MongoAvailable *bool `json:"mongoAvailable,omitempty"`
	// canChange says whether this caller may open or close the port (Admin
	// and up, the route's write policy), so Studio shows the control only to them.
	CanChange bool `json:"canChange"`
	// singleHost marks a project on one Docker or Podman host: its ports are
	// on the host's 127.0.0.1, reached from elsewhere over an SSH tunnel.
	SingleHost bool `json:"singleHost,omitempty"`
	// engine is "mysql" on a MySQL project (ADR 0041), absent on Postgres.
	Engine string `json:"engine,omitempty"`
	// ipv6Address is the database's own IPv6 address (EXC-925), absent unless
	// the dbipv6 flag is on and the project holds one.
	IPv6Address string `json:"ipv6Address,omitempty"`
	// MigrationTools is absent unless a Postgres public port is answering.
	MigrationTools *migrationTools `json:"migrationTools,omitempty"`
}

// dbEndpointRequest is the PUT body. Both fields are optional: a body that
// says nothing about a setting leaves it alone, so Studio can toggle one
// without having to restate the other.
type dbEndpointRequest struct {
	PublicEnabled *bool `json:"publicEnabled"`
	RequireTLS    *bool `json:"requireTls"`
}

// GetDBEndpoint serves GET /api/projects/{projectId}/db-endpoint.
func (h *ProvisioningHandler) GetDBEndpoint(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.dbEndpointRequestProject(w, r)
	if !ok {
		return
	}
	view, err := h.dbEndpoints.Describe(r.Context(), projectID)
	if err != nil {
		writeDBEndpointError(w, err)
		return
	}
	writeJSON(w, dbEndpointResponseFor(view, callerMayChangeDBEndpoint(r), callerSeesClusterAddress(r)))
}

// PutDBEndpoint serves PUT /api/projects/{projectId}/db-endpoint with body
// {"publicEnabled": true, "requireTls": true}.
//
// The TLS choice is applied first, so a caller that turns the endpoint on and
// TLS off in one request is handed a connection string that matches what they
// asked for rather than one for the setting they just replaced.
func (h *ProvisioningHandler) PutDBEndpoint(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.dbEndpointRequestProject(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8*1024)
	var body dbEndpointRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpError(w, errInvalidRequestBody, http.StatusBadRequest)
		return
	}
	view, err := h.applyDBEndpoint(r.Context(), projectID, body)
	if err != nil {
		writeDBEndpointError(w, err)
		return
	}
	writeJSON(w, dbEndpointResponseFor(view, callerMayChangeDBEndpoint(r), callerSeesClusterAddress(r)))
}

// applyDBEndpoint writes whichever settings the body named, and reads the
// endpoint back when it named none.
func (h *ProvisioningHandler) applyDBEndpoint(ctx context.Context, projectID string, body dbEndpointRequest) (service.DBEndpointView, error) {
	var (
		view    service.DBEndpointView
		applied bool
		err     error
	)
	if body.RequireTLS != nil {
		if view, err = h.dbEndpoints.SetRequireTLS(ctx, projectID, *body.RequireTLS); err != nil {
			return service.DBEndpointView{}, err
		}
		applied = true
	}
	if body.PublicEnabled != nil {
		if view, err = h.dbEndpoints.SetPublic(ctx, projectID, *body.PublicEnabled); err != nil {
			return service.DBEndpointView{}, err
		}
		applied = true
	}
	if !applied {
		return h.dbEndpoints.Describe(ctx, projectID)
	}
	return view, nil
}

// dbEndpointRequestProject validates the path project and the wiring shared
// by both verbs, writing the error response itself when either fails.
func (h *ProvisioningHandler) dbEndpointRequestProject(w http.ResponseWriter, r *http.Request) (string, bool) {
	projectID := chi.URLParam(r, "projectId")
	if !isValidID(projectID) {
		httpError(w, "invalid projectId", http.StatusBadRequest)
		return "", false
	}
	if h.dbEndpoints == nil {
		httpError(w, errDBEndpointNotConfigured, http.StatusServiceUnavailable)
		return "", false
	}
	return projectID, true
}

// writeDBEndpointError maps each refusal to what it means for the caller.
// They are deliberately distinct: "this platform offers none", "this project
// cannot have one", "there is no port left" and "we asked and could not
// confirm it" call for four different reactions.
func writeDBEndpointError(w http.ResponseWriter, err error) {
	if writeIfPoolBusy(w, err) || writeIfPortRefusal(w, err) {
		return
	}
	switch {
	case errors.Is(err, service.ErrDBEndpointNotConfigured),
		errors.Is(err, storage.ErrDBEndpointPortsExhausted),
		errors.Is(err, service.ErrDBIPv6Unavailable),
		errors.Is(err, domain.ErrDBIPv6Exhausted),
		errors.Is(err, service.ErrServerCAUnavailable):
		httpError(w, safeError(err), http.StatusServiceUnavailable)
	case errors.Is(err, service.ErrDBEndpointUnsupported),
		errors.Is(err, service.ErrProjectNotActive),
		errors.Is(err, service.ErrNotForMySQL),
		errors.Is(err, service.ErrDBAllowListNotChosen),
		errors.Is(err, service.ErrDBBanDatapath),
		isReplicaRefusal(err),
		errors.Is(err, storage.ErrProjectBusy):
		httpError(w, safeError(err), http.StatusConflict)
	case errors.Is(err, service.ErrDBEndpointNotObserved),
		errors.Is(err, service.ErrTLSSettingNotObserved),
		errors.Is(err, service.ErrDBAllowListNotObserved),
		errors.Is(err, service.ErrDBBanNotObserved),
		errors.Is(err, service.ErrDBIPv6NotObserved):
		writePublicError(w, err, outsideFailed(w))
	default:
		writePublicError(w, err, http.StatusInternalServerError)
	}
}

// callerMayChangeDBEndpoint mirrors the route's write policy for display only.
func callerMayChangeDBEndpoint(r *http.Request) bool {
	return custommw.ProjectAccessFromContext(r.Context()).May(authz.DatabaseUpdateEndpoint)
}

func dbEndpointResponseFor(view service.DBEndpointView, canChange, clusterAddress bool) dbEndpointResponse {
	out := dbEndpointResponse{
		// A single host's ports are the host's to publish, not a caller's.
		CanChange:     canChange && !view.SingleHost,
		ProjectID:     view.ProjectID,
		PublicOffered: view.PublicOffered,
		PublicEnabled: view.Enabled,
		Available:     view.Available,
		Host:          view.Host,
		Port:          view.Port,
		RequireTLS:    view.RequireTLS,
		Database:      view.Database,
		Username:      view.Username,
		ConnectionStrings: dbEndpointConnectionStrings{
			RequireTLS:      view.Connection.RequireTLS,
			AllowPlaintext:  view.Connection.AllowPlaintext,
			MongoRequireTLS: view.Connection.MongoRequireTLS,
		},
		CACertificate:  view.CACertificate,
		MongoPort:      view.MongoPort,
		MongoAvailable: mongoAvailable(view),
		SingleHost:     view.SingleHost,
		Engine:         view.Engine,
		IPv6Address:    view.IPv6Address,
		MigrationTools: migrationToolsFor(view),
	}
	if clusterAddress {
		out.Internal = &dbEndpointInternal{
			Host:                  view.Internal.Host,
			Port:                  view.Internal.Port,
			ConnectionString:      view.Internal.ConnectionString,
			MongoHost:             view.Internal.MongoHost,
			MongoPort:             view.Internal.MongoPort,
			MongoConnectionString: view.Internal.MongoConnectionString,
		}
	}
	return out
}

// callerSeesClusterAddress is true for platform admins, whose console shows
// where a project lives inside the cluster. A customer never sees it.
func callerSeesClusterAddress(r *http.Request) bool {
	user := auth.GetUser(r.Context())
	return user != nil && auth.HasPermission(user.Role, auth.PermManageUsers)
}

// mongoAvailable is a pointer so "false" and "there is no Mongo endpoint" are
// different answers on the wire. A project with no Mongo port has neither
// field; one with a port has both, and false there means the gateway is not
// serving yet.
func mongoAvailable(view service.DBEndpointView) *bool {
	if view.MongoPort == 0 {
		return nil
	}
	available := view.MongoAvailable
	return &available
}
