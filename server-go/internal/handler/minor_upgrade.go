package handler

import (
	"bytes"
	"encoding/json"
	"github.com/excalibase/provisioning-poc/internal/overbreak"
	"io"
	"net/http"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/go-chi/chi/v5"
)

// statusActive is the settled state a project must be in before a rolling
// restart is started on it.
const statusActive = "ACTIVE"

// UpgradeMinorVersion moves a project onto the newest patch release of the
// major it already runs.
//
// The major is read off the project and is never taken from the request. A
// minor upgrade that could name a version would be a major upgrade wearing a
// smaller word, and a major upgrade is a different operation with different
// risks. Re-applying the version the project already records resolves to
// whatever the platform currently serves for that major, which is exactly
// "the newest patch".
//
// Like pause and resume, the answer is the project as the platform now holds
// it, read back from the store. The rolling restart the patch triggers is
// asynchronous, so a client that repainted from an assumed outcome would be
// claiming a state nobody has observed.
func (h *ProvisioningHandler) UpgradeMinorVersion(w http.ResponseWriter, r *http.Request) {
	if h.instances == nil {
		httpError(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	projectID := chi.URLParam(r, "projectId")
	inst, err := h.instances.FindByProjectID(projectID)
	if err != nil || inst == nil {
		overbreak.NothingRan(w)
		writeReadRefusal(w, err, http.StatusNotFound, errProjectNotFound)
		return
	}
	if !readOptionalJSONObject(w, r) {
		return
	}

	if !minorUpgradable(inst) {
		httpError(w, "minor upgrades are available on Kubernetes projects and single-host MySQL projects only", http.StatusBadRequest)
		return
	}
	// A project mid-provision, paused or failing is not in a state a rolling
	// restart should be started on; the same call converges once it settles.
	if inst.Status != statusActive {
		httpError(w, "project is "+inst.Status+"; a minor upgrade needs an active project", http.StatusConflict)
		return
	}
	// A MySQL project moves to the newest catalogue version of its series
	// (ADR 0041); the series is the only one offered.
	if inst.DBType == domain.MySQL {
		h.upgradeMySQLMinor(w, r, projectID)
		return
	}
	// Without a recorded major there is nothing to resolve the newest patch
	// of, and picking one would put bits under a tenant's data that nobody
	// chose.
	if inst.PostgresVersion == "" {
		httpError(w, "project records no PostgreSQL major, so its newest patch cannot be resolved", http.StatusConflict)
		return
	}

	if err := h.svc.UpgradeVersion(r.Context(), projectID, inst.PostgresVersion); err != nil {
		if writeIfPoolBusy(w, err) {
			return
		}
		if orgguard.IsRefusal(err) {
			writeOrgGuardError(w, err)
			return
		}
		writePublicError(w, err, unsettledOr(err, http.StatusInternalServerError))
		return
	}

	got, err := h.instances.FindByProjectID(projectID)
	if err != nil || got == nil {
		writeReadRefusal(w, err, http.StatusNotFound, errProjectNotFound)
		return
	}
	writeJSON(w, map[string]interface{}{
		"projectId":       got.ProjectID,
		"status":          got.Status,
		"currentStage":    got.CurrentStage,
		"postgresVersion": got.PostgresVersion,
	})
}

func (h *ProvisioningHandler) upgradeMySQLMinor(w http.ResponseWriter, r *http.Request, projectID string) {
	if err := h.svc.UpgradeVersion(r.Context(), projectID, config.DefaultMySQLVersion()); err != nil {
		if writeIfPoolBusy(w, err) {
			return
		}
		if orgguard.IsRefusal(err) {
			writeOrgGuardError(w, err)
			return
		}
		writePublicError(w, err, unsettledOr(err, http.StatusInternalServerError))
		return
	}
	got, err := h.instances.FindByProjectID(projectID)
	if err != nil || got == nil {
		writeReadRefusal(w, err, http.StatusNotFound, errProjectNotFound)
		return
	}
	writeJSON(w, map[string]interface{}{
		"projectId":    got.ProjectID,
		"status":       got.Status,
		"currentStage": got.CurrentStage,
		"mysqlVersion": got.MySQLVersion,
	})
}

// minorUpgradable: only the Kubernetes path has a CNPG Cluster to re-pin, and
// a single host's MySQL its own volume (EXC-592). Answering 200 for another
// docker project would report an upgrade that never happened.
func minorUpgradable(inst *domain.DatabaseInstance) bool {
	switch inst.DeploymentMode {
	case "", domain.ModeK8s:
		return true
	case domain.ModeDocker:
		return inst.DBType == domain.MySQL
	}
	return false
}

// maxUpgradeBody is far more than an empty or `{}` body needs.
const maxUpgradeBody = 4 * 1024

// readOptionalJSONObject accepts no body or one JSON object, whose fields the
// upgrade ignores, except one naming a version: the version is never taken from
// the request, and answering 200 would report an upgrade nobody did. Anything
// else is answered 400 here, so a mistyped call is not read as "upgrade with
// nothing asked" (EXC-1055). It reports whether the request may go on.
func readOptionalJSONObject(w http.ResponseWriter, r *http.Request) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxUpgradeBody))
	if err != nil {
		httpError(w, errUpgradeBody, http.StatusBadRequest)
		return false
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return true
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		httpError(w, errUpgradeBody, http.StatusBadRequest)
		return false
	}
	for field := range object {
		if strings.Contains(strings.ToLower(field), "version") {
			httpError(w, errUpgradeVersionAsked, http.StatusBadRequest)
			return false
		}
	}
	return true
}

const (
	errUpgradeBody         = "the request body must be empty or a JSON object"
	errUpgradeVersionAsked = "the version cannot be chosen here: this call moves the database to the newest patch of the version it runs, so send no version; a new major version is a separate upgrade"
)
