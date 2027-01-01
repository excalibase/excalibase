package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

// EXC-1375: a read that failed is not a read that found nothing. The engine,
// auth, the waker and Studio act on 401, 403 and 404, so each of them is told
// 503 and to try again.

var errDatabaseDown = &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}

// readState is what the platform database does to the read under test.
type readState int

const (
	readGone   readState = iota // there is no such record
	readDown                    // the database answers with an error
	readSilent                  // the database never answers
)

type brokenRead struct {
	state   readState
	release chan struct{}
}

// read ends a read the way the state says, with gone as the store's own "not there".
func (b brokenRead) read(gone error) error {
	switch b.state {
	case readGone:
		return gone
	case readSilent:
		<-b.release
	}
	return errDatabaseDown
}

type brokenInstances struct {
	storage.InstanceStore
	brokenRead
}

func (s brokenInstances) FindByProjectID(string) (*domain.DatabaseInstance, error) {
	return nil, s.read(nil)
}

type brokenOrgs struct {
	storage.OrgStore
	brokenRead
}

func (s brokenOrgs) FindOrgByID(context.Context, string) (*domain.Org, error) {
	return nil, s.read(fmt.Errorf("org not found: %w", sql.ErrNoRows))
}

func (s brokenOrgs) GetOrgMember(context.Context, string, string) (*domain.OrgMember, error) {
	return nil, s.read(fmt.Errorf("org member not found: %w", sql.ErrNoRows))
}

func (s brokenOrgs) FindPendingInviteByToken(context.Context, string, time.Time) (*domain.PendingInvite, error) {
	return nil, s.read(storage.ErrInviteInvalid)
}

type brokenTokens struct {
	storage.TokenStore
	brokenRead
}

func (s brokenTokens) FindByTokenHash(context.Context, string) (*domain.AccessToken, error) {
	return nil, s.read(nil)
}

type brokenMetricsKeys struct {
	MetricsKeyStore
	brokenRead
}

func (s brokenMetricsKeys) FindByTokenHash(context.Context, string) (*domain.AccessToken, error) {
	return nil, s.read(nil)
}

type brokenUsers struct {
	storage.UserStore
	brokenRead
}

func (s brokenUsers) FindUserByID(context.Context, string) (*domain.User, error) {
	return nil, s.read(nil)
}

type brokenSecrets struct {
	vault.VaultStore
	down *bool
}

func (s brokenSecrets) GetSecret(path string) ([]byte, error) {
	if *s.down {
		return nil, errDatabaseDown
	}
	return s.VaultStore.GetSecret(path)
}

type brokenWakerReview struct{ brokenRead }

func (a brokenWakerReview) WakerNode(context.Context, string) (string, error) {
	return "", a.read(k8s.ErrWakerTokenRefused)
}

type unusedEndUsers struct{ EndUserManager }

type unusedSDKKeys struct{ SDKKeyManager }

// served runs one handler as a signed-in person, with the path parameters its route has.
func served(handle http.HandlerFunc, body string) *httptest.ResponseRecorder {
	route := chi.NewRouteContext()
	for name, value := range map[string]string{
		"projectId": "proj-1", "orgId": "org-1", "keyId": "k", "tokenHash": "h", "inviteId": "1",
	} {
		route.URLParams.Add(name, value)
	}
	r := httptest.NewRequest(http.MethodPost, "/?cascade=true", strings.NewReader(body))
	ctx := context.WithValue(r.Context(), chi.RouteCtxKey, route)
	ctx = auth.SetUser(ctx, &domain.User{ID: "u1", Role: "user", Active: true})
	w := httptest.NewRecorder()
	handle(w, r.WithContext(ctx))
	return w
}

func provisioningOver(read brokenRead) *ProvisioningHandler {
	instances := brokenInstances{brokenRead: read}
	h := NewProvisioningHandler(service.NewProvisioningService(instances, nil, nil), nil)
	h.SetInstanceStore(instances)
	h.SetPauseService(&service.PauseService{})
	h.SetCreateBudget(&CreateBudget{})
	return h
}

type failedReadCase struct {
	name string
	gone int // what the same request answers when the record is not there
	call func(t *testing.T, read brokenRead) *httptest.ResponseRecorder
}

func provisioningCase(name, body string, handle func(*ProvisioningHandler) http.HandlerFunc) failedReadCase {
	return failedReadCase{name, http.StatusNotFound, func(_ *testing.T, read brokenRead) *httptest.ResponseRecorder {
		return served(handle(provisioningOver(read)), body)
	}}
}

// worstFailedReads are what a machine or a customer acts on at once; they also
// answer a database that never does.
func worstFailedReads() []failedReadCase {
	return []failedReadCase{
		provisioningCase("project info for auth and the engine", "", func(h *ProvisioningHandler) http.HandlerFunc { return h.GetProjectInfo }),
		{"a project's database login", http.StatusNotFound, func(t *testing.T, read brokenRead) *httptest.ResponseRecorder {
			h, _ := vaultHandlerWithProject(t, "proj-1", "ACTIVE")
			h.SetInstanceStore(brokenInstances{brokenRead: read})
			return getVaultSecret(t, h, "projects/proj-1/credentials/excalibase_app")
		}},
		{"the waker's token", http.StatusUnauthorized, func(t *testing.T, read brokenRead) *httptest.ResponseRecorder {
			h, err := NewWakerHandler(brokenWakerReview{read}, &wakerRoutes{}, &wakeAnswers{})
			if err != nil {
				t.Fatal(err)
			}
			r := chi.NewRouter()
			h.Mount(r)
			return wakerFixture{router: r}.call("/internal/waker/routes", "token-1", `{}`)
		}},
		{"an invite at registration", http.StatusBadRequest, func(_ *testing.T, read brokenRead) *httptest.ResponseRecorder {
			return registerWithInvite(brokenOrgs{brokenRead: read})
		}},
		{"revoking an access token", http.StatusNotFound, func(_ *testing.T, read brokenRead) *httptest.ResponseRecorder {
			h := NewAuthHandler(newMockUserStore(), brokenTokens{brokenRead: read})
			return served(h.RevokeToken, "")
		}},
		{"revoking a metrics key", http.StatusNotFound, func(_ *testing.T, read brokenRead) *httptest.ResponseRecorder {
			h := NewMetricsKeysHandler(brokenMetricsKeys{brokenRead: read}, nil)
			return served(h.revoke, "")
		}},
	}
}

func registerWithInvite(orgs storage.OrgStore) *httptest.ResponseRecorder {
	users := newMockUserStore()
	users.users["first"] = &domain.User{ID: "first", Username: "first", Email: "first@example.test", Role: "platform_admin", Active: true}
	h := NewAuthHandler(users, newMockTokenStore())
	h.SetOrgStore(orgs)
	return served(h.Register, `{"username":"newperson","email":"new@example.test","password":"Abcdefg1!long-enough","inviteToken":"abc"}`)
}

func otherFailedReads() []failedReadCase {
	cases := []failedReadCase{
		provisioningCase("project status", "", func(h *ProvisioningHandler) http.HandlerFunc { return h.GetStatus }),
		provisioningCase("project credentials", "", func(h *ProvisioningHandler) http.HandlerFunc { return h.GetCredentials }),
		provisioningCase("maintenance window", "", func(h *ProvisioningHandler) http.HandlerFunc { return h.GetMaintenanceWindow }),
		provisioningCase("pause", "", func(h *ProvisioningHandler) http.HandlerFunc { return h.Pause }),
		provisioningCase("resume", "", func(h *ProvisioningHandler) http.HandlerFunc { return h.Resume }),
		provisioningCase("minor upgrade", "", func(h *ProvisioningHandler) http.HandlerFunc { return h.UpgradeMinorVersion }),
		provisioningCase("add a database", `{"tier":"FREE"}`, func(h *ProvisioningHandler) http.HandlerFunc { return h.AddDatabase }),
		provisioningCase("create budget", "", func(h *ProvisioningHandler) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) { h.allowCreateFor(w, r, "proj-1") }
		}),
		provisioningCase("sign-in providers", "", func(h *ProvisioningHandler) http.HandlerFunc {
			h.authOAuth.Providers = newMemAuthProviderStore()
			return func(w http.ResponseWriter, r *http.Request) { h.authProvidersProject(w, r) }
		}),
		{"app users page", http.StatusNotFound, func(_ *testing.T, read brokenRead) *httptest.ResponseRecorder {
			h := NewEndUsersHandler(unusedEndUsers{}, brokenInstances{brokenRead: read}, brokenOrgs{brokenRead: read}, nil)
			return served(h.List, "")
		}},
		{"API keys page", http.StatusNotFound, func(_ *testing.T, read brokenRead) *httptest.ResponseRecorder {
			h := NewSDKKeysHandler(unusedSDKKeys{}, brokenInstances{brokenRead: read}, brokenOrgs{brokenRead: read}, nil, nil)
			return served(h.List, "")
		}},
		{"delete an organization as staff", http.StatusNotFound, func(_ *testing.T, read brokenRead) *httptest.ResponseRecorder {
			h := &AdminHandler{orgStore: brokenOrgs{brokenRead: read}, provSvc: &service.ProvisioningService{}}
			return served(h.RevokeOrg, `{"reason":"abuse reported"}`)
		}},
	}
	return append(cases, orgFailedReads()...)
}

func orgCase(name string, handle func(brokenOrgs) http.HandlerFunc) failedReadCase {
	return failedReadCase{name, http.StatusNotFound, func(_ *testing.T, read brokenRead) *httptest.ResponseRecorder {
		return served(handle(brokenOrgs{brokenRead: read}), `{"tier":"STANDARD","reason":"asked by them"}`)
	}}
}

func orgFailedReads() []failedReadCase {
	org := func(orgs brokenOrgs) *OrgHandler { return NewOrgHandler(orgs, newMockUserStore()) }
	asPlatform := func(handle http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			ctx := auth.SetUser(r.Context(), &domain.User{ID: "u1", Role: "platform_admin", Active: true})
			handle(w, r.WithContext(auth.SetToken(ctx, serviceVaultToken())))
		}
	}
	return []failedReadCase{
		orgCase("organization page", func(o brokenOrgs) http.HandlerFunc { return org(o).GetOrg }),
		orgCase("organization record", func(o brokenOrgs) http.HandlerFunc { return asPlatform(org(o).GetOrg) }),
		orgCase("organization change", func(o brokenOrgs) http.HandlerFunc { return asPlatform(org(o).UpdateOrg) }),
		orgCase("organization members", func(o brokenOrgs) http.HandlerFunc { return org(o).ListOrgMembers }),
		orgCase("project members", func(o brokenOrgs) http.HandlerFunc { return org(o).ListProjectMembers }),
		orgCase("pending invites", func(o brokenOrgs) http.HandlerFunc { return org(o).ListPendingInvites }),
		orgCase("refused organization action", func(o brokenOrgs) http.HandlerFunc { return org(o).UpdateOrg }),
		orgCase("organization plan", func(o brokenOrgs) http.HandlerFunc { return org(o).SetOrgTier }),
		orgCase("credits", func(o brokenOrgs) http.HandlerFunc {
			h := NewCreditsHandler(nil, o, "")
			return func(w http.ResponseWriter, r *http.Request) { h.member(w, r) }
		}),
		orgCase("plan budget", func(o brokenOrgs) http.HandlerFunc { return NewPlanBudgetHandler(nil, o).Report }),
	}
}

func assertTryAgain(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if w.Code != http.StatusServiceUnavailable || w.Header().Get(headerRetryAfter) == "" {
		t.Errorf("got %d, Retry-After %q, %s; want 503 with Retry-After", w.Code, w.Header().Get(headerRetryAfter), w.Body.String())
	}
	if strings.Contains(w.Body.String(), "dial tcp") {
		t.Errorf("the answer carries the cause: %s", w.Body.String())
	}
}

func TestAFailedReadSaysTryAgain(t *testing.T) {
	for _, c := range append(worstFailedReads(), otherFailedReads()...) {
		t.Run(c.name, func(t *testing.T) {
			assertTryAgain(t, c.call(t, brokenRead{state: readDown}))
		})
	}
}

func TestARecordThatIsNotThereStillAnswersAsItDid(t *testing.T) {
	for _, c := range append(worstFailedReads(), otherFailedReads()...) {
		t.Run(c.name, func(t *testing.T) {
			if w := c.call(t, brokenRead{state: readGone}); w.Code != c.gone {
				t.Errorf("got %d %s, want %d", w.Code, w.Body.String(), c.gone)
			}
		})
	}
}

// A database that stops talking never fails a read by itself.
func TestTheWorstReadsGiveUpOnASilentDatabase(t *testing.T) {
	shortLookups(t)
	for _, c := range worstFailedReads() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- c.call(t, brokenRead{state: readSilent, release: release}) }()
			select {
			case w := <-answered:
				assertTryAgain(t, w)
			case <-time.After(callLookupTimeout + 3*time.Second):
				t.Errorf("still waiting after %s", callLookupTimeout+3*time.Second)
			}
		})
	}
}

// The second step of a sign-in reads and writes four times before a session is made.
type brokenMFA struct {
	*fakeMFAStore
	brokenRead
	at string
}

func (s brokenMFA) StudioMFAChallengeUser(ctx context.Context, hash string, now time.Time) (string, error) {
	if s.at == "challenge" {
		return "", s.read(storage.ErrStudioMFAChallengeInvalid)
	}
	return s.fakeMFAStore.StudioMFAChallengeUser(ctx, hash, now)
}

func (s brokenMFA) ReserveStudioMFAChallengeAttempt(ctx context.Context, hash string, now time.Time, limit int) (string, error) {
	if s.at == "attempt" {
		return "", s.read(storage.ErrStudioMFAChallengeInvalid)
	}
	return s.fakeMFAStore.ReserveStudioMFAChallengeAttempt(ctx, hash, now, limit)
}

func (s brokenMFA) ConsumeStudioMFAChallenge(ctx context.Context, hash string, now time.Time) (string, error) {
	if s.at == "spend" {
		return "", s.read(storage.ErrStudioMFAChallengeInvalid)
	}
	return s.fakeMFAStore.ConsumeStudioMFAChallenge(ctx, hash, now)
}

func secondStep(t *testing.T, at string, read brokenRead) *httptest.ResponseRecorder {
	t.Helper()
	f := newMFAFixture(t)
	const token, code = "interim-token", "recovery-one"
	enrolled := f.clock.Add(-time.Hour)
	f.store.factors[mfaUserID] = &domain.StudioMFA{UserID: mfaUserID, EnrolledAt: &enrolled}
	f.store.codes[mfaUserID] = map[string]bool{hashRecovery(mfaUserID, code): false}
	f.store.challenges[auth.HashToken(token)] = &fakeChallenge{user: mfaUserID, expires: f.clock.Add(time.Minute)}
	if at == "account" {
		f.h.auth.userStore = brokenUsers{brokenRead: read}
	}
	f.h.store = brokenMFA{fakeMFAStore: f.store, brokenRead: read, at: at}
	return served(f.h.CompleteLogin, `{"mfaToken":"`+token+`","recoveryCode":"`+code+`"}`)
}

func TestSecondStepFailedReadSaysTryAgain(t *testing.T) {
	shortLookups(t)
	for _, at := range []string{"challenge", "account", "attempt", "spend"} {
		t.Run(at, func(t *testing.T) {
			assertTryAgain(t, secondStep(t, at, brokenRead{state: readDown}))
			if w := secondStep(t, at, brokenRead{state: readGone}); w.Code != http.StatusUnauthorized {
				t.Errorf("a step that is gone: got %d %s, want 401", w.Code, w.Body.String())
			}
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			assertTryAgain(t, secondStep(t, at, brokenRead{state: readSilent, release: release}))
		})
	}
}

// A vault record that cannot be read is not a secret that is not there.
func TestSecretThatCannotBeReadSaysTryAgain(t *testing.T) {
	down := false
	v, err := vault.NewWithStore(brokenSecrets{vault.NewMemoryStore(), &down})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Init(1, 1); err != nil {
		t.Fatal(err)
	}
	h := NewVaultHandler(v)
	h.SetInstanceStore(activeProject(t, "proj-1"))
	h.SetOrgStore(fakestore.NewOrgs())
	if w := getVaultSecret(t, h, "projects/proj-1/credentials/excalibase_app"); w.Code != http.StatusNotFound {
		t.Errorf("a secret that is not filed: got %d %s, want 404", w.Code, w.Body.String())
	}
	down = true
	assertTryAgain(t, getVaultSecret(t, h, "projects/proj-1/credentials/excalibase_app"))
}

func activeProject(t *testing.T, projectID string) *fakestore.Instances {
	t.Helper()
	instances := fakestore.NewInstances()
	if err := instances.Create(&domain.DatabaseInstance{ProjectID: projectID, OrgID: "org", Status: "ACTIVE"}); err != nil {
		t.Fatal(err)
	}
	return instances
}

// The admin who takes back a service's token was told "token not found" when
// the account behind it could not be read.
func TestRevokingAServiceTokenWhenItsOwnerCannotBeReadSaysTryAgain(t *testing.T) {
	for _, caller := range []*domain.AccessToken{nil, serviceVaultToken()} {
		tokens := newMockTokenStore()
		tokens.tokens["h"] = &domain.AccessToken{TokenHash: "h", UserID: "svc", TokenPrefix: "exc_svc"}
		h := NewAuthHandler(brokenUsers{brokenRead: brokenRead{state: readDown}}, tokens)
		w := served(func(w http.ResponseWriter, r *http.Request) {
			ctx := auth.SetUser(r.Context(), &domain.User{ID: "boss", Role: "platform_admin", Active: true})
			h.RevokeToken(w, r.WithContext(auth.SetToken(ctx, caller)))
		}, "")
		assertTryAgain(t, w)
		if _, kept := tokens.tokens["h"]; !kept {
			t.Error("the token is gone")
		}
	}
}

// Project info has two more reads after the project: both say when to come back.
func TestProjectInfoLaterReadsSayWhenToComeBack(t *testing.T) {
	instances := activeProject(t, "proj-1")
	h := NewProvisioningHandler(service.NewProvisioningService(instances, nil, nil),
		brokenOrgs{brokenRead: brokenRead{state: readDown}})
	assertTryAgain(t, served(h.GetProjectInfo, ""))
}

type unreadableCors struct{ storage.ProjectCorsStore }

func (unreadableCors) GetCorsOrigins(context.Context, string) ([]string, error) {
	return nil, errDatabaseDown
}

// The settings and the owner's standing are read after the project.
func TestProjectAnswersWaitingOnLaterReadsSayWhenToComeBack(t *testing.T) {
	instances := activeProject(t, "proj-1")
	h := NewProvisioningHandler(service.NewProvisioningService(instances, nil, nil),
		&adminOrgStore{org: &domain.Org{ID: "org", Slug: "acme"}})
	h.SetCorsStore(unreadableCors{})
	assertTryAgain(t, served(h.GetProjectInfo, ""))

	unreadable := orgguard.New(instances, func(context.Context) (map[string]bool, error) { return nil, errDatabaseDown })
	h.SetServingGuard(unreadable)
	assertTryAgain(t, served(h.GetProjectInfo, ""))
	v, _ := vaultHandlerWithProject(t, "proj-1", "ACTIVE")
	v.SetServingGuard(unreadable)
	assertTryAgain(t, getVaultSecret(t, v, "projects/proj-1/credentials/excalibase_app"))
}

type keysUnreadable struct{}

func (keysUnreadable) VerifyEndUser(string, string) (jwt.MapClaims, error) {
	return nil, errKeysUnavailable
}

func TestAppUserStorageSaysWhenToComeBackWhileTheKeysCannotBeRead(t *testing.T) {
	h := NewEndUserStorageHandler(nil, keysUnreadable{}, nil)
	assertTryAgain(t, served(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Authorization", "Bearer some-token")
		h.verifyCaller(w, r, "proj-1")
	}, ""))
}

// Another token of a service is rotated only once its owner is read.
func TestRotatingAServiceTokenWhenItsOwnerCannotBeReadSaysTryAgain(t *testing.T) {
	tokens := newMockTokenStore()
	tokens.tokens["h"] = &domain.AccessToken{TokenHash: "h", UserID: "svc", TokenPrefix: "exc_svc"}
	h := NewAuthHandler(brokenUsers{brokenRead: brokenRead{state: readDown}}, tokens)
	assertTryAgain(t, served(func(w http.ResponseWriter, r *http.Request) {
		ctx := auth.SetUser(r.Context(), &domain.User{ID: "svc", Role: "platform_admin", Active: true})
		h.RotateToken(w, r.WithContext(auth.SetToken(ctx, serviceVaultToken())))
	}, "{}"))
}

// readsOnce answers the first read of a project and fails every later one.
type readsOnce struct {
	storage.InstanceStore
	reads *int
}

func (s readsOnce) FindByProjectID(id string) (*domain.DatabaseInstance, error) {
	if *s.reads++; *s.reads > 1 {
		return nil, errDatabaseDown
	}
	return s.InstanceStore.FindByProjectID(id)
}

// The upgrade has started by the time the project is read back.
func TestMinorUpgradeThatCannotReadTheProjectBackSaysTryAgain(t *testing.T) {
	t.Cleanup(config.PublishPostgresCatalogForTest())
	const major = "17"
	mysql := &domain.DatabaseInstance{ProjectID: "my-1", OrgID: "o", Status: "ACTIVE", DBType: domain.MySQL,
		DeploymentMode: domain.ModeK8s, Tier: domain.Free, Namespace: "o-my-1", MySQLVersion: "8.4.9"}
	for name, inst := range map[string]*domain.DatabaseInstance{"postgres": activeK8sProject("pg-1", major), "mysql": mysql} {
		t.Run(name, func(t *testing.T) {
			store, _ := storage.NewFileSystemStore(t.TempDir())
			mock := k8s.NewMockClient()
			if inst.DBType == domain.MySQL {
				seedMySQLProject(t, store, mock, inst)
			} else {
				seedUpgradableProject(t, store, mock, inst)
			}
			svc := service.NewProvisioningService(store, provisioner.NewFactory(provisioner.NewMySQLProvisioner(mock)), mock)
			svc.SetBackgroundRunner(func(func()) {})
			h := NewProvisioningHandler(svc, nil)
			h.SetInstanceStore(readsOnce{store, new(int)})
			r := chi.NewRouter()
			r.Route("/api/provision", func(r chi.Router) { h.Routes(r) })
			assertTryAgain(t, postUpgrade(t, r, inst.ProjectID))
		})
	}
}

func seedMySQLProject(t *testing.T, store *storage.FileSystemStore, mock *k8s.MockClient, inst *domain.DatabaseInstance) {
	t.Helper()
	if err := store.Create(inst); err != nil {
		t.Fatal(err)
	}
	image, _ := config.MySQLImage(inst.MySQLVersion)
	cluster, err := k8s.BuildMySQLCluster(k8s.MySQLClusterOpts{ProjectID: inst.ProjectID, Namespace: inst.Namespace, Image: image,
		Tier: config.TierConfig{Instances: 1, StorageSize: "5Gi", Memory: "512Mi", CPU: "0.5"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := mock.ApplyCRD(context.Background(), k8s.MOCOClusterGVR, inst.Namespace, cluster); err != nil {
		t.Fatal(err)
	}
}

// The database login itself is read after the project.
func TestSecretReadThatNeverAnswersGivesUp(t *testing.T) {
	shortLookups(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	silent := false
	v, err := vault.NewWithStore(silentSecrets{vault.NewMemoryStore(), &silent, release})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Init(1, 1); err != nil {
		t.Fatal(err)
	}
	h := NewVaultHandler(v)
	h.SetInstanceStore(activeProject(t, "proj-1"))
	h.SetOrgStore(fakestore.NewOrgs())
	silent = true
	assertTryAgain(t, getVaultSecret(t, h, "projects/proj-1/credentials/excalibase_app"))
}

type silentSecrets struct {
	vault.VaultStore
	silent  *bool
	release chan struct{}
}

func (s silentSecrets) GetSecret(path string) ([]byte, error) {
	if *s.silent {
		<-s.release
	}
	return s.VaultStore.GetSecret(path)
}
