//go:build integration

package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/adminaccess"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/projectdb"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
	"github.com/excalibase/provisioning-poc/pkg/vault"
	chimw "github.com/go-chi/chi/v5/middleware"
)

// The guard walks read every route the production wiring mounts, over a real platform database. The
// routes come from the router, so a new one is walked without anybody adding it.

// The marker planted in the platform's internal values, and the address it reports.
const (
	leakMarker  = "zzleak"
	leakAddress = "10.91.92.93"
)

// offlineTransport keeps the walk off the network: every outside call fails as a lost dependency would.
type offlineTransport struct{ reason string }

func (o offlineTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New(o.reason)
}

// guardCluster is the mocked cluster, except that app logs are read by the real client from a
// stand-in API server: what it puts in a line is part of what a customer reads.
type guardCluster struct {
	*k8s.MockClient
	logs *k8s.Client
}

func (c *guardCluster) AppLogs(ctx context.Context, namespace, appID string, opts k8s.AppLogOptions) (k8s.AppLogPage, error) {
	if c.AppLogsErr != nil {
		return k8s.AppLogPage{}, c.AppLogsErr
	}
	return c.logs.AppLogs(ctx, namespace, appID, opts)
}

// newGuardCluster answers every pod list with one marked pod, and every log read with one line.
func newGuardCluster(t *testing.T) *guardCluster {
	t.Helper()
	pod := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: leakMarker + "-pod-7d9f8-abcde"},
		Spec:   corev1.PodSpec{NodeName: leakMarker + "-node", Containers: []corev1.Container{{Name: "app"}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/log") {
			fmt.Fprintf(w, "%s the server is ready\n", time.Now().UTC().Format(time.RFC3339Nano))
			return
		}
		w.Header().Set(contentTypeHeader, jsonContentType)
		_ = json.NewEncoder(w).Encode(corev1.PodList{Items: []corev1.Pod{pod}})
	}))
	t.Cleanup(server.Close)
	clientset, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL, Transport: &http.Transport{}})
	if err != nil {
		t.Fatal(err)
	}
	return &guardCluster{MockClient: k8s.NewMockClient(), logs: k8s.NewClientFromInterfaces(clientset, nil)}
}

type guardWorld struct {
	*pgWorld
	kube  *guardCluster
	vault *vault.Vault
	deps  *handlerDeps
}

// guardConfig is the fullest install: every optional feature given its settings, so it is mounted.
func guardConfig(t *testing.T) config.AppConfig {
	t.Helper()
	for _, flag := range features.All() {
		t.Setenv("FEATURE_"+strings.ToUpper(string(flag)), "true")
	}
	cfg := offeringEverything(t, config.Load())
	cfg.DeploymentMode, cfg.AppHostingEnabled, cfg.MySQLEnabled = "cloud", true, true
	cfg.StoragePath = t.TempDir()
	cfg.AppRegistry.TokenKeyPEM = guardSigningKeyPEM(t)
	cfg.FileStorage = config.FileStorageConfig{AccessKeyID: "guard", SecretAccessKey: "guard-secret",
		Endpoint: "http://files.guard.invalid:3900", Bucket: "guard", Region: "auto"}
	cfg.DenoRuntimeSecret = "guard-runtime-secret"
	cfg.AuthInternalURL, cfg.S3PublicURL = "http://auth.guard.invalid:24000", "https://s3.example.test"
	cfg.TriageOwnerRefKey = strings.Repeat("g", 40)
	cfg.EmailProvider, cfg.ResendAPIKey = "resend", "guard-resend"
	cfg.ResendFrom.Address = "no-reply@example.test"
	cfg.AppDomainIssuer, cfg.LogForwarderToken = "guard-issuer", "guard-forwarder-token"
	cfg.DBEndpointDomain, cfg.DBEndpointPorts = "db.example.test", domain.PortRange{Min: 30000, Max: 30999}
	// A git build runner needs a real cluster; without one the routes answer as an install with builds off.
	cfg.SitesGitBuildsEnabled = false
	cfg.PublicBaseURL, cfg.StudioURL = "https://api.example.test", "https://studio.example.test"
	return cfg
}

func guardSigningKeyPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

// quietGuardLogs keeps thousands of expected failures out of the test log.
func quietGuardLogs(t *testing.T) {
	t.Helper()
	silenceRecovererStacks(t)
	output, logger := log.Writer(), chimw.DefaultLogger
	log.SetOutput(io.Discard)
	chimw.DefaultLogger = func(next http.Handler) http.Handler { return next }
	t.Cleanup(func() { log.SetOutput(output); chimw.DefaultLogger = logger })
}

// newGuardWorld wires the server the way runServer does, with the cluster mocked and no network.
func newGuardWorld(t *testing.T, offline string) *guardWorld {
	t.Helper()
	quietGuardLogs(t)
	transport := http.DefaultTransport
	http.DefaultTransport = offlineTransport{reason: offline}
	t.Cleanup(func() { http.DefaultTransport = transport })

	store := pgstore.New(t)
	cfg := guardConfig(t)
	localVault, err := newLocalVault(vault.NewMemoryStore(), true, filepath.Join(t.TempDir(), "unseal.key"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { localVault.Close() })
	// End users of the customer's app sign with this key.
	publicDER, err := x509.MarshalPKIXPublicKey(&policySigningKey(t).PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := localVault.Put("pki/signing/public", map[string]string{"key": string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER}))}); err != nil {
		t.Fatal(err)
	}
	kube := newGuardCluster(t)
	// A platform admin exists, so nothing asks for the first-admin setup token.
	if err := store.CreateUser(context.Background(), &domain.User{ID: "guard-admin", Username: "guard-admin",
		Email: "guard-admin@guard.example.test", PasswordHash: "x", Role: "platform_admin", Active: true, Kind: domain.UserKindHuman}); err != nil {
		t.Fatal(err)
	}

	parameterGroups, err := buildParameterGroupStore(store)
	if err != nil {
		t.Fatal(err)
	}
	history, err := buildMigrationHistory(context.Background(), cfg, store)
	if err != nil {
		t.Fatal(err)
	}
	budget, err := buildStorageBudget(cfg, kube)
	if err != nil {
		t.Fatal(err)
	}
	factory, docker := buildProvisionerFactory(cfg, kube, store)
	projectDB := projectdb.NewOpener(store, localVault, projectdb.OverridesFromEnv(), projectdb.PoolLimits{
		MaxOpenConns: 1, MaxPools: 4, StatementTimeout: time.Second, LockTimeout: time.Second})
	t.Cleanup(func() { projectDB.Close() })
	functions := buildFunctionHandler(cfg, localVault, store, store, kube, projectDB, nil)
	provSvc, claimer := buildProvisioningService(provisioningServiceArgs{cfg: cfg, store: store, sqlStore: store,
		factory: factory, k8sClient: kube, vc: localVault, dockerClientRef: docker, migrationHistory: history})
	provSvc.SetStorageBudget(budget)
	wireReplicaBuilder(cfg, provSvc, kube)

	deps := buildHandlerDeps(handlerDepsArgs{cfg: cfg, store: store, sqlStore: store, k8sClient: kube,
		vc: localVault, localVault: localVault, provSvc: provSvc, pgStore: parameterGroups,
		migrationHistory: history, dockerClient: docker, claimer: claimer, budget: budget, projectDB: projectDB})
	deps.fnHandler = functions
	deps.ready = newReadiness(cfg, store, localVault)
	deps.streams = newStreamGate()
	wireSchemaHandler(provSvc, deps.schemaHandler)
	wireGuardLifecycle(t, guardWiring{cfg: cfg, deps: deps, store: store, kube: kube, vault: localVault,
		factory: factory, provSvc: provSvc, claimer: claimer, projectDB: projectDB})
	deps.wakerHandler, deps.projectWakeHandler = matrixWaker(t), matrixProjectWake(t)
	t.Cleanup(deps.stopMetricsHistory)
	// The walk tests answers, not budgets: production's limits would answer 429 for most of it.
	unlimited := custommw.RateLimit(custommw.PerUser, 1_000_000, time.Second)
	deps.rlUnauth, deps.rlStatus, deps.rlAuthed, deps.rlDataPlane = unlimited, unlimited, unlimited, unlimited
	deps.rlMailSend, deps.rlTokenCreate, deps.rlOrgCreate, deps.rlMetricsScrape = unlimited, unlimited, unlimited, unlimited
	deps.rlTrustVerify = unlimited
	deps.rateTable = ratelimit.NewPostgres(store.DB())
	deps.adminGateOverride = &adminaccess.GateConfig{}

	world := &pgWorld{t: t, store: store, persons: map[string]*pgPerson{}}
	world.router = buildRouter(cfg, store, store, deps)
	return &guardWorld{pgWorld: world, kube: kube, vault: localVault, deps: deps}
}

// guardRoutes is every mounted route a customer's request can name. CORS preflight and CONNECT are
// answered above routing, TRACE and HEAD carry no body of their own.
func (w *guardWorld) routes() []routepolicy.Key {
	w.t.Helper()
	var keys []routepolicy.Key
	for _, key := range mountedRoutes(w.t, w.router) {
		switch key.Method {
		case http.MethodOptions, http.MethodConnect, http.MethodTrace, http.MethodHead:
			continue
		}
		keys = append(keys, key)
	}
	if len(keys) < 300 {
		w.t.Fatalf("the walk found only %d routes; the router lost mounts", len(keys))
	}
	return keys
}

type guardAnswer struct {
	code    int
	header  http.Header
	body    string
	crashed bool
}

// ask sends one request and reports a handler that died: the router's recoverer answers those with a bare 500.
func (w *guardWorld) ask(token, method, path, body string, internal bool) guardAnswer {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(ctx)
	// MCP refuses a request that does not say it takes both.
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	serve := w.router
	if internal {
		serve = custommw.MarkInternalListener(w.router)
	}
	recorder := httptest.NewRecorder()
	serve.ServeHTTP(recorder, req)
	answer := guardAnswer{code: recorder.Code, header: recorder.Header(), body: recorder.Body.String()}
	answer.crashed = answer.code == http.StatusInternalServerError && answer.body == ""
	return answer
}

// orgOf is the organization a cloud account gets when it first signs in.
func (w *guardWorld) orgOf(person *pgPerson) string {
	w.t.Helper()
	var id string
	if err := w.store.DB().QueryRow(`SELECT org_id FROM org_members WHERE user_id = $1 AND role = 'owner'`, person.id).Scan(&id); err != nil {
		w.t.Fatalf("org of %s: %v", person.name, err)
	}
	return id
}

// guardWiring is what the second half of the wiring needs.
type guardWiring struct {
	cfg       config.AppConfig
	deps      *handlerDeps
	store     *postgres.Store
	kube      *guardCluster
	vault     *vault.Vault
	factory   *provisioner.Factory
	provSvc   *service.ProvisioningService
	claimer   service.ProjectOperationClaimer
	projectDB *projectdb.Opener
}

// wireGuardLifecycle repeats what runServer wires after the handlers exist.
func wireGuardLifecycle(t *testing.T, g guardWiring) {
	t.Helper()
	cfg, deps, store, kube, vc := g.cfg, g.deps, g.store, g.kube, g.vault
	factory, provSvc, claimer, projectDB := g.factory, g.provSvc, g.claimer, g.projectDB
	endpoints := buildDBEndpointService(cfg, store, store, kube, claimer)
	if endpoints == nil {
		t.Fatal("public database endpoints were not built")
	}
	reads := service.NewDBReadAddressService(endpoints, store, cfg.Features())
	reads.UseReaderLogins(provSvc)
	deps.provHandler.SetDBEndpointService(reads)
	deps.dbAllowListHandler.SetAPI(endpoints)
	deps.dbBansHandler.SetAPI(endpoints)
	deps.dbReadAddressHandler.SetAPI(reads)
	provSvc.SetPublicEndpointReconciler(reads)

	scheduler, stopScheduler := startBackupScheduler(cfg, store, deps.backupHandler)
	t.Cleanup(stopScheduler)
	wireBackupScheduler(deps.backupHandler, provSvc, scheduler)

	pausers, enginePausers := buildPausers(cfg, factory)
	pause := service.NewPauseService(service.PauseServiceConfig{Instances: store, Pausers: pausers, EnginePausers: enginePausers,
		Backups: deps.backupHandler.Service(), Replication: provSvc, Poller: service.NewPausePoller(time.Second),
		Claimer: claimer, Endpoints: reads})
	deps.provHandler.SetPauseService(pause)
	deps.provHandler.SetInstanceStore(store)
	wireDeletionPause(provSvc, pause)
	wireInPlaceRestore(deps.backupHandler.Service(), provSvc, store, vc, nil, projectDB, deps.schemaHandler)
	t.Cleanup(wireMajorUpgrades(cfg, store, majorUpgradeDeps{store: store, provSvc: provSvc,
		backupSvc: deps.backupHandler.Service(), kube: kube, vault: vc}, deps))
	t.Cleanup(wireRestoreOrchestrator(cfg, store, store, deps, provSvc))
}
