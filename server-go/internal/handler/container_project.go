package handler

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/excalibase/provisioning-poc/internal/overbreak"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/membership"
	"github.com/excalibase/provisioning-poc/internal/iam/orgreport"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// ContainerOrgs is the part of the org store the container routes use.
type ContainerOrgs interface {
	membership.Getter
	membership.OrgLister
}

// ProjectLimit says how many projects the org's plan allows; zero or less is unlimited.
type ProjectLimit func(ctx context.Context, orgID string) (int, error)

// ProjectLimitSentence is the sentence a project refused for want of a slot is answered with: the plan's limit
// and the caller's own projects that hold the slots. The service builds it, as it does for every other path.
type ProjectLimitSentence func(ctx context.Context, orgID string, limit int) string

// ContainerProjectView is a project container as the API shows it.
type ContainerProjectView struct {
	ID        string                  `json:"id"`
	OrgID     string                  `json:"orgId"`
	Name      string                  `json:"name"`
	Status    domain.ProjectStatus    `json:"status"`
	CreatedAt time.Time               `json:"createdAt"`
	Services  []domain.ProjectService `json:"services"`
	// AddFailure is set while the last add of a database failed and none has been added since.
	AddFailure *ContainerAddFailure `json:"addFailure,omitempty"`
}

// ContainerProjectHandler is the API of project containers (EXC-764 P4): create
// one empty, list them, list what one holds, delete an empty one.
type ContainerProjectHandler struct {
	// creates limits attempts per hour (EXC-1131); nil allows all.
	creates  *CreateBudget
	projects storage.ProjectWriteStore
	orgs     ContainerOrgs
	limit    ProjectLimit
	refusal  ProjectLimitSentence
	guard    *orgguard.Guard
	// databases adds a database to a project; nil where none can be built.
	databases ContainerDatabaseAdder
	// databaseStates names the databases that are down or unknown (EXC-1202).
	databaseStates DatabaseStatesLookup
}

func NewContainerProjectHandler(projects storage.ProjectWriteStore, orgs ContainerOrgs, limit ProjectLimit) *ContainerProjectHandler {
	return &ContainerProjectHandler{projects: projects, orgs: orgs, limit: limit}
}

// SetLimitSentence says what a refused create answers; without it the answer is the short fixed text.
func (h *ContainerProjectHandler) SetLimitSentence(refusal ProjectLimitSentence) { h.refusal = refusal }

// SetOrgGuard refuses creating a project in the org of a suspended owner.
func (h *ContainerProjectHandler) SetOrgGuard(guard *orgguard.Guard) { h.guard = guard }

const (
	errContainerNotEmpty = "this project still holds services; delete them first"
	errKeepBackups       = "keep_backups must be true or false"
	errContainerFailed   = "the project request failed"
	errProjectNameLength = "the project name must be 1 to 100 characters"
	// errProjectLimitReached is the refusal when the sentence naming the holders cannot be built.
	errProjectLimitReached = "your plan's project limit is reached"
)

type createContainerRequest struct {
	OrgID string `json:"orgId"`
	Name  string `json:"name"`
}

func (h *ContainerProjectHandler) Create(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	var req createContainerRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		httpError(w, errInvalidRequest, http.StatusBadRequest)
		return
	}
	name, ok := domain.NormalizeProjectName(req.Name)
	if req.OrgID == "" {
		httpError(w, "a project needs an org", http.StatusBadRequest)
		return
	}
	if !ok {
		httpError(w, errProjectNameLength, http.StatusBadRequest)
		return
	}
	orgreport.Resolved(r.Context(), req.OrgID)
	if !mayCreateInOrg(w, r, h.orgs, req.OrgID, user.ID, authz.ProjectCreate) {
		return
	}
	if err := h.guard.CheckOrg(r.Context(), req.OrgID); err != nil {
		overbreak.NothingRan(w)
		writeOrgGuardError(w, err)
		return
	}
	if !h.creates.Allow(w, r, req.OrgID) {
		return
	}
	if h.createAsStudioDoes(w, r, req.OrgID, user.ID, name) {
		return
	}
	project, err := h.createProject(r.Context(), req.OrgID, user.ID, name)
	switch {
	case errors.Is(err, storage.ErrOrgProjectLimitReached):
		httpError(w, h.limitRefusal(r.Context(), req.OrgID), http.StatusConflict)
	case err != nil:
		httpError(w, errContainerFailed, http.StatusInternalServerError)
	default:
		writeJSONStatus(w, http.StatusCreated, containerView(r.Context(), project, []domain.ProjectService{}))
	}
}

// limitRefusal is the answer to a create at the plan's limit. The org is the caller's own (it passed the
// membership check above), never a name taken from the request body alone.
func (h *ContainerProjectHandler) limitRefusal(ctx context.Context, orgID string) string {
	if h.refusal == nil || h.limit == nil {
		return errProjectLimitReached
	}
	limit, err := h.limit(ctx, orgID)
	if err != nil || limit <= 0 {
		return errProjectLimitReached
	}
	return h.refusal(ctx, orgID, limit)
}

func (h *ContainerProjectHandler) createProject(ctx context.Context, orgID, ownerID, name string) (*domain.Project, error) {
	limit, err := h.limit(ctx, orgID)
	if err != nil {
		return nil, err
	}
	project := &domain.Project{OrgID: orgID, OwnerID: ownerID, Name: name, Status: domain.ProjectActive}
	err = h.projects.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		if err := w.CreateProjectWithinLimit(ctx, project, limit); err != nil {
			return err
		}
		project.Namespace = orgID + "-" + project.ID
		return w.UpdateProject(ctx, project)
	})
	return project, err
}

func (h *ContainerProjectHandler) List(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	orgs, list, err := callerOrgs(r.Context(), h.orgs, user.ID)
	if err != nil {
		writeListError(w, err, http.StatusInternalServerError, errContainerFailed)
		return
	}
	views := []ContainerProjectView{}
	states := readDatabaseStates(r.Context(), h.databaseStates)
	for _, org := range orgs {
		projects, err := h.projects.ProjectsOfOrg(r.Context(), org.ID)
		if err != nil {
			httpError(w, errContainerFailed, http.StatusInternalServerError)
			return
		}
		if len(projects) == 0 {
			continue
		}
		held, err := h.projects.ServicesOfOrg(r.Context(), org.ID)
		if err != nil {
			httpError(w, errContainerFailed, http.StatusInternalServerError)
			return
		}
		for i := range projects {
			if projects[i].Status == domain.ProjectDeleted || !policyctx.ListAllows(list, org.ID, projects[i].ID, "", authz.ProjectGet) {
				continue // a container the sweep has yet to remove answers 404 everywhere, and one the policies hide is not named
			}
			services := held[projects[i].ID]
			if services == nil {
				services = []domain.ProjectService{} // a container that holds nothing lists [], never null
			}
			if !boundKeyNames(auth.GetToken(r.Context()), projects[i].ID, services) {
				continue
			}
			views = append(views, containerView(r.Context(), &projects[i], withDatabaseStates(shownServices(visibleServices(list, org.ID, projects[i].ID, services)), states)))
		}
	}
	writeJSON(w, views)
}

func (h *ContainerProjectHandler) Services(w http.ResponseWriter, r *http.Request) {
	container, ok := h.containerForCaller(w, r, authz.ProjectGet)
	if !ok {
		return
	}
	services, err := h.projects.ServicesOfProject(r.Context(), container.ID)
	if err != nil {
		httpError(w, errContainerFailed, http.StatusInternalServerError)
		return
	}
	list, err := h.servicesList(r.Context(), container.OrgID)
	if err != nil {
		writeListError(w, err, http.StatusInternalServerError, errContainerFailed)
		return
	}
	writeJSON(w, withDatabaseStates(shownServices(visibleServices(list, container.OrgID, container.ID, services)),
		readDatabaseStates(r.Context(), h.databaseStates)))
}

// servicesList is what the policies say about the services of one org's container for the caller; nil while they
// have no say, and for a service account, which its own decision already scoped.
func (h *ContainerProjectHandler) servicesList(ctx context.Context, orgID string) (policyctx.ProjectList, error) {
	user := auth.GetUser(ctx)
	if user == nil {
		return nil, nil
	}
	return policyctx.ListPolicy(ctx, user.ID, []string{orgID})
}

// keepBackupsParam names the query parameter that says what a delete does with the project's service backups.
const (
	keepBackupsParam = "keep_backups"
	keepBackupsYes   = "true"
	keepBackupsNo    = "false"
)

// backupChoiceOf reads keep_backups: absent keeps the backups, like a final snapshot a database delete retains;
// only the literal true or false is accepted, anything else is refused rather than guessed, because the answer cannot be undone.
func backupChoiceOf(r *http.Request) (storage.BackupChoice, bool) {
	values, given := r.URL.Query()[keepBackupsParam]
	if !given {
		return storage.KeepBackups, true
	}
	if len(values) != 1 {
		return storage.KeepBackups, false
	}
	switch values[0] {
	case keepBackupsYes:
		return storage.KeepBackups, true
	case keepBackupsNo:
		return storage.DeleteBackups, true
	}
	return storage.KeepBackups, false
}

// Delete removes an empty project. An empty one's service backups are held for the retention period before the
// purge removes them, unless the caller passes keep_backups=false, in which case the purge removes them, with
// their stored objects, on its next pass. Nothing lists or restores held backups yet.
//
// A project created without a database is held by a placeholder row: it is deleted as any project with a
// database is, its apps and sites with it, waiting time and delete now included (EXC-426).
func (h *ContainerProjectHandler) Delete(w http.ResponseWriter, r *http.Request) {
	container, ok := h.containerForCaller(w, r, authz.ProjectDelete)
	if !ok {
		return
	}
	choice, valid := backupChoiceOf(r)
	if !valid {
		httpError(w, errKeepBackups, http.StatusBadRequest)
		return
	}
	if h.deletedWithoutDatabase(w, r, container, choice) {
		return
	}
	err := h.projects.WithV2Writer(r.Context(), func(writer storage.ProjectWriter) error {
		return writer.DeleteEmptyProject(r.Context(), container.ID, choice)
	})
	switch {
	case errors.Is(err, storage.ErrContainerNotEmpty):
		httpError(w, errContainerNotEmpty, http.StatusConflict)
	case err != nil:
		httpError(w, errContainerFailed, http.StatusInternalServerError)
	default:
		writeJSON(w, deletedResponse{Status: statusDeleted, Backups: backupsOutcome(choice)})
	}
}

// deletedWithoutDatabase answers the delete of a project whose only database is the placeholder of one
// without a database; false leaves the request to the delete of an empty project.
func (h *ContainerProjectHandler) deletedWithoutDatabase(w http.ResponseWriter, r *http.Request, container *domain.Project, choice storage.BackupChoice) bool {
	if h.databases == nil {
		return false
	}
	services, err := h.projects.ServicesOfProject(r.Context(), container.ID)
	if err != nil {
		httpError(w, errContainerFailed, http.StatusInternalServerError)
		return true
	}
	return h.databases.DeleteWithoutDatabase(w, r, services, choice)
}

func backupsOutcome(choice storage.BackupChoice) string {
	if choice == storage.DeleteBackups {
		return statusDeleted
	}
	return "kept"
}

// containerForCaller resolves the path id (a container id, or the id of one of
// its databases) to a container the caller holds the action in. Anything
// else is the same 404.
func (h *ContainerProjectHandler) containerForCaller(w http.ResponseWriter, r *http.Request, action authz.Action) (*domain.Project, bool) {
	user := auth.GetUser(r.Context())
	id := chi.URLParam(r, snapshotProjectParam)
	var container *domain.Project
	var err error
	if domain.IsContainerID(id) {
		container, err = h.projects.FindProject(r.Context(), id)
	} else {
		container, err = h.projects.ProjectForDatabase(r.Context(), id)
	}
	if errors.Is(err, storage.ErrContainerNotFound) {
		httpError(w, errNotFound, http.StatusNotFound)
		return nil, false
	}
	if err != nil {
		httpError(w, errContainerFailed, http.StatusInternalServerError)
		return nil, false
	}
	if account, isAccount := auth.GetServiceAccountPrincipal(r.Context()); isAccount {
		return h.containerForAccount(w, r, container, account, action)
	}
	member, may, readable := h.callerOnContainer(r, container, id, user.ID, action)
	if !readable {
		httpError(w, errContainerFailed, http.StatusServiceUnavailable)
		return nil, false
	}
	if !may {
		code := http.StatusNotFound
		if member {
			code = http.StatusForbidden
		}
		httpError(w, errNotFound, code)
		return nil, false
	}
	return container, true
}

// callerOnContainer is whether the caller is in the container's org and may do the action on it. While the policies
// decide, that is their answer about this project, so a grant on one project reaches it and no other, and member is
// whether they let the caller see the project at all: a caller they hide it from is told it is not there. readable
// is false when those policies could not be read.
func (h *ContainerProjectHandler) callerOnContainer(r *http.Request, container *domain.Project, pathID, userID string, action authz.Action) (member, may, readable bool) {
	standing := policyctx.ProjectStanding(r.Context(), userID, pathID)
	if standing == nil {
		member, may = mayInOrg(r.Context(), h.orgs, container.OrgID, userID, action)
		return member, may, true
	}
	member, err := standing.Member()
	return member && standing.May(authz.ProjectGet), member && standing.May(action), err == nil
}

// containerForAccount answers for a service account without asking a role: its decision allowed this action on
// one project of its org, and the container the path names must be that project.
func (h *ContainerProjectHandler) containerForAccount(w http.ResponseWriter, r *http.Request, container *domain.Project, account auth.Principal, action authz.Action) (*domain.Project, bool) {
	permit, ok := auth.ServiceAccountPermitOf(r.Context())
	if !ok || permit.Action != string(action) || permit.ProjectID != container.ID || container.OrgID != account.OrgID || permit.OrgID != container.OrgID {
		httpError(w, errNotFound, http.StatusNotFound)
		return nil, false
	}
	return container, true
}

func containerView(ctx context.Context, project *domain.Project, services []domain.ProjectService) ContainerProjectView {
	return ContainerProjectView{ID: project.ID, OrgID: project.OrgID, Name: project.Name, Status: project.Status,
		CreatedAt: project.CreatedAt, Services: services, AddFailure: addFailureView(ctx, project)}
}

type deletedResponse struct {
	Status string `json:"status"`
	// Backups says what the delete did with the project's service backups: "kept" means held for the
	// retention period before the purge (not restorable through any surface yet), "deleted" means due for the purge now.
	Backups string `json:"backups,omitempty"`
}

const statusDeleted = "deleted"

// SetCreateBudget limits how often projects and databases are created.
func (h *ContainerProjectHandler) SetCreateBudget(budget *CreateBudget) { h.creates = budget }
