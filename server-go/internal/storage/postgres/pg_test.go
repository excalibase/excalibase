//go:build integration

package postgres

import (
	"errors"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

const (
	testUser1       = "user-1"
	testApplyCNPG   = "apply CNPG cluster"
	testDelHash     = "del-hash"
	testAliceCorp   = "alice-corp"
	testRoleFmt     = "role: got %q"
	testMyProject   = "my-project"
	testOrgInv      = "org-inv"
	testNewGuyEmail = "newguy@test.com"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	ctx := uncheckedCtx()

	containerPwd := testutil.FixturePassword("pg-container")
	if err := imagepull.EnsureLocal(ctx, testimages.Postgres16Alpine); err != nil {
		t.Fatal(err)
	}
	pgContainer, err := containerstart.Start(ctx, func() (*postgres.PostgresContainer, error) {
		return postgres.Run(ctx, testimages.Postgres16Alpine,
			postgres.WithDatabase("platform_test"),
			postgres.WithUsername("platform"),
			postgres.WithPassword(containerPwd),
			pgready.Wait(),
		)
	}, containerstart.Terminate)
	if err != nil {
		t.Fatalf("start postgres container: %v", err)
	}
	t.Cleanup(func() { pgContainer.Terminate(ctx) })

	host, _ := pgContainer.Host(ctx)
	port, _ := pgContainer.MappedPort(ctx, "5432/tcp")

	dsn := fmt.Sprintf("postgres://platform:%s@%s:%s/platform_test?sslmode=disable", containerPwd, host, port.Port())

	store, err := New(dsn)
	if err != nil {
		t.Fatalf("New postgres store: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	// Most tests seed projects for orgs they never create.
	if err := store.RelaxOrgGuardForTests(); err != nil {
		t.Fatal(err)
	}
	return store
}

// TestInstance_DeploymentMode_RoundTrips covers the new column added by
// migration 000007. Without persistence here, BackupAdapter dispatch
// would always hit the zero-value mode for cloud-deployed instances.
func TestInstance_DeploymentMode_RoundTrips(t *testing.T) {
	store := testStore(t)
	cases := []struct {
		name string
		mode domain.DeploymentMode
	}{
		{"k8s", domain.ModeK8s},
		{"docker", domain.ModeDocker},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			id := "mode-" + c.name
			if err := store.Create(&domain.DatabaseInstance{
				ProjectID: id, OrgID: "org1", Status: "ACTIVE",
				DeploymentMode: c.mode,
			}); err != nil {
				t.Fatalf("Save: %v", err)
			}
			got, err := store.FindByProjectID(id)
			if err != nil || got == nil {
				t.Fatalf("FindByProjectID: %v", err)
			}
			if got.DeploymentMode != c.mode {
				t.Errorf("deploymentMode: got %q, want %q", got.DeploymentMode, c.mode)
			}
		})
	}
}

func TestInstance_LegacyRow_DefaultsToK8s(t *testing.T) {
	store := testStore(t)
	if err := store.Create(&domain.DatabaseInstance{
		ProjectID: "legacy-1", OrgID: "org1", Status: "ACTIVE",
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	got, err := store.FindByProjectID("legacy-1")
	if err != nil || got == nil {
		t.Fatalf("FindByProjectID: %v", err)
	}
	if got.DeploymentMode != domain.ModeK8s {
		t.Errorf("legacy row deploymentMode: got %q, want k8s", got.DeploymentMode)
	}
}

// --- Instance tests ---

func TestInstanceSaveAndFind(t *testing.T) {
	store := testStore(t)
	port := 5432
	now := time.Now()
	ft := &domain.FlexTime{Time: now}

	inst := &domain.DatabaseInstance{
		ProjectID: "test-db", OrgID: "org1", DBType: domain.PostgreSQL,
		Tier: domain.Standard, Namespace: "org1-test-db",
		Host: "host.local", Port: &port, DatabaseName: "app",
		Username: "app", Password: testutil.FixturePassword("pg-inst"), SSLMode: "require",
		Status: "ACTIVE", CurrentStage: domain.StageCompleted,
		CreatedAt: ft,
	}

	if err := store.Create(inst); err != nil {
		t.Fatalf("Save: %v", err)
	}

	got, err := store.FindByProjectID("test-db")
	if err != nil {
		t.Fatalf("FindByProjectID: %v", err)
	}
	if got == nil {
		t.Fatal("not found")
	}
	if got.Host != "host.local" {
		t.Errorf("host: got %s", got.Host)
	}
	if got.Password != "" {
		t.Error("the owner password must not be stored")
	}
	if got.Status != "ACTIVE" {
		t.Errorf("status: got %s", got.Status)
	}
}

func TestInstanceFindAll(t *testing.T) {
	store := testStore(t)
	store.Create(&domain.DatabaseInstance{ProjectID: "a", OrgID: "org", Status: "ACTIVE"})
	store.Create(&domain.DatabaseInstance{ProjectID: "b", OrgID: "org", Status: "ACTIVE"})

	all, _ := store.FindAll()
	if len(all) != 2 {
		t.Errorf("expected 2, got %d", len(all))
	}
}

func TestInstanceDelete(t *testing.T) {
	store := testStore(t)
	store.Create(&domain.DatabaseInstance{ProjectID: "del", Status: "ACTIVE"})
	store.Delete("del")

	got, _ := store.FindByProjectID("del")
	if got != nil {
		t.Error("should be nil after delete")
	}
}

func TestInstanceUpdate(t *testing.T) {
	store := testStore(t)
	store.Create(&domain.DatabaseInstance{ProjectID: "upd", Status: "PROVISIONING"})
	if err := store.Update(&domain.DatabaseInstance{ProjectID: "upd", Status: "ACTIVE"}); err != nil {
		t.Fatalf("Update: %v", err)
	}

	got, _ := store.FindByProjectID("upd")
	if got.Status != "ACTIVE" {
		t.Errorf("status: got %s, want ACTIVE", got.Status)
	}
}

func TestInstanceOwnerID(t *testing.T) {
	store := testStore(t)

	store.Create(&domain.DatabaseInstance{ProjectID: "owned-1", OwnerID: testUser1, Status: "ACTIVE"})
	store.Create(&domain.DatabaseInstance{ProjectID: "owned-2", OwnerID: testUser1, Status: "ACTIVE"})
	store.Create(&domain.DatabaseInstance{ProjectID: "other", OwnerID: "user-2", Status: "ACTIVE"})

	owned, err := store.FindByOwner(testUser1)
	if err != nil {
		t.Fatalf("FindByOwner: %v", err)
	}
	if len(owned) != 2 {
		t.Errorf("expected 2 for user-1, got %d", len(owned))
	}

	got, _ := store.FindByProjectID("owned-1")
	if got.OwnerID != testUser1 {
		t.Errorf("ownerID: got %s, want user-1", got.OwnerID)
	}
}

func TestInstanceNotFound(t *testing.T) {
	store := testStore(t)
	got, _ := store.FindByProjectID("nope")
	if got != nil {
		t.Error("expected nil")
	}
}

func TestInstancePersistsDisplayNameAndRollbackFields(t *testing.T) {
	store := testStore(t)
	inst := &domain.DatabaseInstance{
		ProjectID:     "proj_a1b2c3d4e5",
		ProjectName:   "My Cool App 🚀",
		OrgID:         "org1",
		Status:        "FAILED",
		CurrentStage:  domain.StageFailed,
		CurrentStep:   testApplyCNPG,
		FailureStage:  domain.StageCRDDeployment,
		FailureStep:   testApplyCNPG,
		FailureReason: "forbidden: CRD missing",
		RollbackLog:   `[{"name":"delete namespace","ok":true}]`,
	}
	if err := store.Create(inst); err != nil {
		t.Fatalf("Save: %v", err)
	}
	got, err := store.FindByProjectID("proj_a1b2c3d4e5")
	if err != nil || got == nil {
		t.Fatalf("FindByProjectID: %v", err)
	}
	if got.ProjectName != "My Cool App 🚀" {
		t.Errorf("ProjectName: got %q", got.ProjectName)
	}
	if got.CurrentStep != testApplyCNPG {
		t.Errorf("CurrentStep: got %q", got.CurrentStep)
	}
	if got.FailureStage != domain.StageCRDDeployment {
		t.Errorf("FailureStage: got %s", got.FailureStage)
	}
	if got.FailureStep != testApplyCNPG {
		t.Errorf("FailureStep: got %q", got.FailureStep)
	}
	if got.RollbackLog != `[{"name":"delete namespace","ok":true}]` {
		t.Errorf("RollbackLog: got %q", got.RollbackLog)
	}
}

// --- User tests ---

func TestUserCreateAndFind(t *testing.T) {
	store := testStore(t)
	ctx := uncheckedCtx()

	user := &domain.User{
		ID: "u1", Username: "admin", Email: "admin@test.com",
		PasswordHash: strings.Join([]string{"$2a$10$", "fakehash-pg-test"}, ""), Role: "admin", Active: true,
	}

	if err := store.CreateUser(ctx, user); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	got, err := store.FindUserByID(ctx, "u1")
	if err != nil || got == nil {
		t.Fatalf("FindByID: %v", err)
	}
	if got.Username != "admin" {
		t.Errorf("username: got %s", got.Username)
	}
	if got.PasswordHash != strings.Join([]string{"$2a$10$", "fakehash-pg-test"}, "") {
		t.Errorf("password hash not stored")
	}

	byName, _ := store.FindUserByUsername(ctx, "admin")
	if byName == nil {
		t.Fatal("FindByUsername returned nil")
	}

	byEmail, _ := store.FindUserByEmail(ctx, "admin@test.com")
	if byEmail == nil {
		t.Fatal("FindByEmail returned nil")
	}
}

func TestUserFindAll(t *testing.T) {
	store := testStore(t)
	ctx := uncheckedCtx()

	store.CreateUser(ctx, &domain.User{ID: "u1", Username: "a", Email: "a@t.com", Role: "admin", Active: true})
	store.CreateUser(ctx, &domain.User{ID: "u2", Username: "b", Email: "b@t.com", Role: "viewer", Active: true})

	all, _ := store.FindAllUsers(ctx)
	if len(all) != 2 {
		t.Errorf("expected 2, got %d", len(all))
	}
}

func TestHasHumanUserIgnoresServicePrincipals(t *testing.T) {
	store := testStore(t)
	ctx := uncheckedCtx()
	has := func() bool {
		t.Helper()
		got, err := store.HasHumanUser(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if has() {
		t.Fatal("an empty platform has no human user")
	}
	if err := store.CreateUser(ctx, &domain.User{ID: "s1", Username: "svc", Email: "svc@svc.excalibase.internal", Role: "platform_admin", Active: true, Kind: domain.UserKindService}); err != nil {
		t.Fatal(err)
	}
	if has() {
		t.Fatal("a service principal is not a person")
	}
	if err := store.CreateUser(ctx, &domain.User{ID: "h1", Username: "ada", Email: "ada@t.com", Role: "viewer", Active: true}); err != nil {
		t.Fatal(err)
	}
	if !has() {
		t.Fatal("a human account (a blank kind counts as human) must be seen")
	}
}

func TestUserDelete(t *testing.T) {
	store := testStore(t)
	ctx := uncheckedCtx()

	store.CreateUser(ctx, &domain.User{ID: "del", Username: "del", Email: "d@t.com", Role: "viewer", Active: true})
	store.DeleteUser(ctx, "del")

	got, _ := store.FindUserByID(ctx, "del")
	if got != nil {
		t.Error("should be nil")
	}
}

func TestUpdateUserPassword(t *testing.T) {
	store := testStore(t)
	ctx := uncheckedCtx()

	pwUser := testutil.FixtureToken("pwuser")
	user := &domain.User{
		ID: "u-pw", Username: pwUser, Email: "pw@test.com",
		PasswordHash: testutil.FixturePasswordHash(), Role: "viewer", Active: true,
	}
	if err := store.CreateUser(ctx, user); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	newHashPg := testutil.FixtureToken("new-pw-hash-pg")
	if err := store.UpdateUserPassword(ctx, pwUser, newHashPg); err != nil {
		t.Fatalf("UpdateUserPassword: %v", err)
	}

	got, err := store.FindUserByUsername(ctx, pwUser)
	if err != nil || got == nil {
		t.Fatalf("FindUserByUsername: %v", err)
	}
	if got.PasswordHash != newHashPg {
		t.Errorf("password hash: got %s, want newhash", got.PasswordHash)
	}
}

func TestFindUserByIDNotFound(t *testing.T) {
	store := testStore(t)
	ctx := uncheckedCtx()

	got, err := store.FindUserByID(ctx, "nonexistent-id")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != nil {
		t.Error("should return nil for nonexistent user")
	}
}

// --- Token tests ---

func TestTokenCreateAndFind(t *testing.T) {
	store := testStore(t)
	ctx := uncheckedCtx()

	store.CreateUser(ctx, &domain.User{ID: "tu1", Username: testutil.FixtureToken("tokenuser"), Email: "t@t.com", Role: "admin", Active: true})

	tok := &domain.AccessToken{
		TokenHash:   "hashvalue123",
		TokenPrefix: "prefix123456",
		UserID:      "tu1",
		Name:        "My Token",
	}
	if err := store.CreateToken(ctx, tok); err != nil {
		t.Fatalf("CreateToken: %v", err)
	}

	got, err := store.FindByTokenHash(ctx, "hashvalue123")
	if err != nil {
		t.Fatalf("FindByTokenHash: %v", err)
	}
	if got == nil {
		t.Fatal("FindByTokenHash returned nil")
	}
	if got.UserID != "tu1" {
		t.Errorf("UserID: got %s, want tu1", got.UserID)
	}
}

func TestTokenListByUser(t *testing.T) {
	store := testStore(t)
	ctx := uncheckedCtx()

	store.CreateUser(ctx, &domain.User{ID: "lu1", Username: testutil.FixtureToken("listuser"), Email: "l@t.com", Role: "admin", Active: true})
	store.CreateToken(ctx, &domain.AccessToken{TokenHash: "h1", TokenPrefix: "p1__________", UserID: "lu1", Name: "T1"})
	store.CreateToken(ctx, &domain.AccessToken{TokenHash: "h2", TokenPrefix: "p2__________", UserID: "lu1", Name: "T2"})

	tokens, err := store.ListTokensByUser(ctx, "lu1")
	if err != nil {
		t.Fatalf("ListTokensByUser: %v", err)
	}
	if len(tokens) != 2 {
		t.Errorf("expected 2 tokens, got %d", len(tokens))
	}
}

func TestTokenDelete(t *testing.T) {
	store := testStore(t)
	ctx := uncheckedCtx()

	store.CreateUser(ctx, &domain.User{ID: "du1", Username: testutil.FixtureToken("deluser"), Email: "d@t.com", Role: "admin", Active: true})
	store.CreateToken(ctx, &domain.AccessToken{TokenHash: testDelHash, TokenPrefix: "delhash12345", UserID: "du1", Name: "Del"})

	if err := store.DeleteToken(ctx, testDelHash); err != nil {
		t.Fatalf("DeleteToken: %v", err)
	}

	got, _ := store.FindByTokenHash(ctx, testDelHash)
	if got != nil {
		t.Error("token should be nil after deletion")
	}
}

func TestTokenExpiryRoundTrip(t *testing.T) {
	store := testStore(t)
	ctx := uncheckedCtx()
	store.CreateUser(ctx, &domain.User{ID: "eu1", Username: testutil.FixtureToken("expuser"), Email: "e@t.com", Role: "admin", Active: true})

	expires := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Microsecond)
	store.CreateToken(ctx, &domain.AccessToken{TokenHash: "exp-h", TokenPrefix: "exp_________", UserID: "eu1", Name: "E", ExpiresAt: &expires})
	store.CreateToken(ctx, &domain.AccessToken{TokenHash: "never-h", TokenPrefix: "nvr_________", UserID: "eu1", Name: "N"})

	got, _ := store.FindByTokenHash(ctx, "exp-h")
	if got.ExpiresAt == nil || !got.ExpiresAt.Equal(expires) {
		t.Errorf("expiresAt: got %v want %v", got.ExpiresAt, expires)
	}
	never, _ := store.FindByTokenHash(ctx, "never-h")
	if never.ExpiresAt != nil {
		t.Errorf("nil expiry must persist as NULL, got %v", never.ExpiresAt)
	}
}

func TestTokenUpdateExpiry(t *testing.T) {
	store := testStore(t)
	ctx := uncheckedCtx()
	store.CreateUser(ctx, &domain.User{ID: "ue1", Username: testutil.FixtureToken("updexp"), Email: "u@t.com", Role: "admin", Active: true})
	store.CreateToken(ctx, &domain.AccessToken{TokenHash: "upd-h", TokenPrefix: "upd_________", UserID: "ue1", Name: "U"})

	grace := time.Now().Add(10 * time.Minute).UTC().Truncate(time.Microsecond)
	if err := store.UpdateTokenExpiry(ctx, "upd-h", &grace); err != nil {
		t.Fatalf("UpdateTokenExpiry: %v", err)
	}
	got, _ := store.FindByTokenHash(ctx, "upd-h")
	if got.ExpiresAt == nil || !got.ExpiresAt.Equal(grace) {
		t.Errorf("expiresAt after update: got %v want %v", got.ExpiresAt, grace)
	}
	if err := store.UpdateTokenExpiry(ctx, "upd-h", nil); err != nil {
		t.Fatalf("UpdateTokenExpiry(nil): %v", err)
	}
	if got, _ = store.FindByTokenHash(ctx, "upd-h"); got.ExpiresAt != nil {
		t.Errorf("nil should clear expiry, got %v", got.ExpiresAt)
	}
}

func TestTokenTouchLastUsed(t *testing.T) {
	store := testStore(t)
	ctx := uncheckedCtx()
	store.CreateUser(ctx, &domain.User{ID: "lu2", Username: testutil.FixtureToken("lastused"), Email: "lu@t.com", Role: "admin", Active: true})
	store.CreateToken(ctx, &domain.AccessToken{TokenHash: "touch-h", TokenPrefix: "tch_________", UserID: "lu2", Name: "T"})

	at := time.Now().UTC().Truncate(time.Microsecond)
	if err := store.TouchTokenLastUsed(ctx, "touch-h", at); err != nil {
		t.Fatalf("TouchTokenLastUsed: %v", err)
	}
	got, _ := store.FindByTokenHash(ctx, "touch-h")
	if got.LastUsed == nil || !got.LastUsed.Equal(at) {
		t.Errorf("lastUsed: got %v want %v", got.LastUsed, at)
	}
}

// TestTokenRotationFlow drives the store calls the rotate handler makes:
// insert the replacement, then shorten the old token to the grace window.
func TestTokenRotationFlow(t *testing.T) {
	store := testStore(t)
	ctx := uncheckedCtx()
	store.CreateUser(ctx, &domain.User{ID: "ru1", Username: testutil.FixtureToken("rotuser"), Email: "r@t.com", Role: "admin", Active: true})
	created := time.Now().UTC().Truncate(time.Microsecond)
	oldExpiry := created.Add(30 * 24 * time.Hour)
	store.CreateToken(ctx, &domain.AccessToken{TokenHash: "old-h", TokenPrefix: "old_________", UserID: "ru1", Name: "ci", Scopes: "read", CreatedAt: &created, ExpiresAt: &oldExpiry})

	old, _ := store.FindByTokenHash(ctx, "old-h")
	newExpiry := created.Add(30 * 24 * time.Hour)
	if err := store.CreateToken(ctx, &domain.AccessToken{TokenHash: "new-h", TokenPrefix: "new_________", UserID: old.UserID, Name: old.Name, Scopes: old.Scopes, ExpiresAt: &newExpiry}); err != nil {
		t.Fatalf("create replacement: %v", err)
	}
	grace := created.Add(5 * time.Minute)
	if err := store.UpdateTokenExpiry(ctx, "old-h", &grace); err != nil {
		t.Fatalf("shorten old: %v", err)
	}

	tokens, _ := store.ListTokensByUser(ctx, "ru1")
	if len(tokens) != 2 {
		t.Fatalf("expected old+new, got %d", len(tokens))
	}
	replacement, _ := store.FindByTokenHash(ctx, "new-h")
	if replacement.Scopes != "read" || replacement.Name != "ci" {
		t.Errorf("replacement must keep scopes+name: %+v", replacement)
	}
	shortened, _ := store.FindByTokenHash(ctx, "old-h")
	if shortened.ExpiresAt == nil || !shortened.ExpiresAt.Equal(grace) {
		t.Errorf("old expiry: got %v want %v", shortened.ExpiresAt, grace)
	}
}

// --- Metrics tests ---

func TestMetricsAppendAndHistory(t *testing.T) {
	store := testStore(t)
	ctx := uncheckedCtx()

	store.Create(&domain.DatabaseInstance{ProjectID: "m-db", Status: "ACTIVE"})

	now := &domain.FlexTime{Time: time.Now()}
	active := 5
	maxConn := 100
	store.AppendMetrics(ctx, &domain.DatabaseMetrics{
		ProjectID: "m-db", Timestamp: now, MetricsAvailable: true,
		HealthStatus: "HEALTHY", ActiveConnections: &active, MaxConnections: &maxConn,
	})

	hist, _ := store.GetMetricsHistory(ctx, "m-db", 10)
	if len(hist) != 1 {
		t.Fatalf("expected 1, got %d", len(hist))
	}
	if *hist[0].ActiveConnections != 5 {
		t.Errorf("connections: got %d", *hist[0].ActiveConnections)
	}
}

// A week of samples a minute apart is kept whole; only rows past the cutoff go.
func TestMetricsKeepEverySampleUntilPruned(t *testing.T) {
	store := testStore(t)
	ctx := uncheckedCtx()
	start := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	cpu, memoryMB := 12.5, int64(205)
	for minute := 0; minute < 150; minute++ {
		if err := store.AppendMetrics(ctx, &domain.DatabaseMetrics{
			ProjectID: "m-db", Timestamp: &domain.FlexTime{Time: start.Add(time.Duration(minute) * time.Minute)},
			MetricsAvailable: true, CPUUsagePercent: &cpu, MemoryUsageMB: &memoryMB,
		}); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	if hist, _ := store.GetMetricsHistory(ctx, "m-db", 1000); len(hist) != 150 {
		t.Fatalf("kept %d samples, want 150", len(hist))
	}

	if err := store.PruneMetricsBefore(ctx, start.Add(100*time.Minute)); err != nil {
		t.Fatalf("prune: %v", err)
	}
	hist, err := store.GetMetricsHistory(ctx, "m-db", 1000)
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(hist) != 50 || !hist[len(hist)-1].Timestamp.Equal(start.Add(100*time.Minute)) {
		t.Fatalf("after prune: %d samples, oldest %v", len(hist), hist[len(hist)-1].Timestamp)
	}
	if *hist[0].CPUUsagePercent != 12.5 || *hist[0].MemoryUsageMB != 205 {
		t.Fatalf("figures did not round-trip: %+v", hist[0])
	}
}

// --- Alert tests ---

func TestAlertSaveAndQuery(t *testing.T) {
	store := testStore(t)
	ctx := uncheckedCtx()

	now := &domain.FlexTime{Time: time.Now()}
	store.SaveAlert(ctx, &domain.Alert{
		ID: "a1", ProjectID: "db1", Severity: "WARNING",
		Message: "CPU high", Timestamp: now,
	})

	active, _ := store.GetActiveAlerts(ctx)
	if len(active) != 1 {
		t.Errorf("expected 1 active, got %d", len(active))
	}

	forProject, _ := store.GetActiveAlertsForProject(ctx, "db1")
	if len(forProject) != 1 {
		t.Errorf("expected 1 for project, got %d", len(forProject))
	}

	hist, _ := store.GetAlertHistory(ctx, 100)
	if len(hist) != 1 {
		t.Errorf("expected 1 in history, got %d", len(hist))
	}
}

// --- Audit log tests ---

func TestAuditLog(t *testing.T) {
	store := testStore(t)
	ctx := uncheckedCtx()

	now := time.Now()
	store.LogAudit(ctx, &domain.AuditEntry{
		UserID: "u1", Action: "provision", Resource: "instance",
		ResourceID: "db1", Timestamp: &now,
	})

	entries, _ := store.QueryAudit(ctx, 10)
	if len(entries) != 1 {
		t.Errorf("expected 1, got %d", len(entries))
	}
	if entries[0].Action != "provision" {
		t.Errorf("action: got %s", entries[0].Action)
	}
}

func TestAuditLogKeepsProjectTokenAndDoor(t *testing.T) {
	store := testStore(t)
	ctx := uncheckedCtx()

	if err := store.LogAudit(ctx, &domain.AuditEntry{
		UserID: "u1", Action: "mcp.tool_call", Resource: "mcp_tool", ResourceID: "list_tables",
		ProjectID: "proj-a", TokenHash: "hash-1", Via: domain.AuditViaMCP,
	}); err != nil {
		t.Fatalf("LogAudit: %v", err)
	}
	var projectID, tokenHash, via string
	if err := store.DB().QueryRowContext(ctx,
		`SELECT project_id, token_hash, via FROM audit_log WHERE resource_id = 'list_tables'`,
	).Scan(&projectID, &tokenHash, &via); err != nil {
		t.Fatalf("read back: %v", err)
	}
	if projectID != "proj-a" || tokenHash != "hash-1" || via != domain.AuditViaMCP {
		t.Fatalf("got project=%q token=%q via=%q", projectID, tokenHash, via)
	}
}

func TestQueryProjectAuditListsOneProjectsCallsThroughOneDoor(t *testing.T) {
	store := testStore(t)
	ctx := uncheckedCtx()
	base := time.Now().Add(-time.Hour)
	for i, entry := range []domain.AuditEntry{
		{ResourceID: "list_tables", ProjectID: "proj-a", TokenHash: "hash-1", Via: domain.AuditViaMCP},
		{ResourceID: "apply_migration", ProjectID: "proj-a", TokenHash: "hash-2", Via: domain.AuditViaMCP},
		{ResourceID: "other_project", ProjectID: "proj-b", TokenHash: "hash-1", Via: domain.AuditViaMCP},
		{ResourceID: "studio_call", ProjectID: "proj-a"},
	} {
		at := base.Add(time.Duration(i) * time.Minute)
		entry.UserID, entry.Action, entry.Resource, entry.Timestamp = "u1", "mcp.tool_call", "mcp_tool", &at
		if err := store.LogAudit(ctx, &entry); err != nil {
			t.Fatalf("LogAudit: %v", err)
		}
	}
	entries, err := store.QueryProjectAudit(ctx, "proj-a", domain.AuditViaMCP, 10)
	if err != nil {
		t.Fatalf("QueryProjectAudit: %v", err)
	}
	if len(entries) != 2 || entries[0].ResourceID != "apply_migration" || entries[1].ResourceID != "list_tables" {
		t.Fatalf("want proj-a's MCP calls, newest first; got %+v", entries)
	}
	if entries[0].TokenHash != "hash-2" || entries[0].ProjectID != "proj-a" || entries[0].Via != domain.AuditViaMCP {
		t.Fatalf("entry fields not read back: %+v", entries[0])
	}
	for _, tc := range []struct {
		project, hash string
		want          bool
	}{{"proj-a", "hash-1", true}, {"proj-a", "hash-2", true}, {"proj-b", "hash-2", false}, {"proj-a", "hash-9", false}} {
		used, err := store.ProjectAuditUsedToken(ctx, tc.project, domain.AuditViaMCP, tc.hash)
		if err != nil || used != tc.want {
			t.Errorf("%s %s: used=%v err=%v", tc.project, tc.hash, used, err)
		}
	}
}

// --- Org tests ---

func setupOrgTest(t *testing.T) (*Store, string) {
	t.Helper()
	store := testStore(t)
	ctx := uncheckedCtx()

	store.CreateUser(ctx, &domain.User{
		ID: testUser1, Username: testutil.FixtureToken("alice"), Email: "alice@test.com",
		PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true,
	})
	return store, testUser1
}

func TestCreateAndFindOrg(t *testing.T) {
	store, userID := setupOrgTest(t)
	ctx := uncheckedCtx()

	org := &domain.Org{
		ID: "org-1", Name: "Alice Corp", Slug: testAliceCorp,
		Tier: domain.Free, OwnerID: userID,
	}
	if err := store.CreateOrg(ctx, org); err != nil {
		t.Fatalf("CreateOrg: %v", err)
	}

	got, err := store.FindOrgByID(ctx, "org-1")
	if err != nil {
		t.Fatalf("FindOrgByID: %v", err)
	}
	if got.Name != "Alice Corp" {
		t.Errorf("name: got %q", got.Name)
	}
	if got.Slug != testAliceCorp {
		t.Errorf("slug: got %q", got.Slug)
	}

	got2, err := store.FindOrgBySlug(ctx, testAliceCorp)
	if err != nil {
		t.Fatalf("FindOrgBySlug: %v", err)
	}
	if got2.ID != "org-1" {
		t.Errorf("id: got %q", got2.ID)
	}
}

func TestFindOrgsByUser(t *testing.T) {
	store, userID := setupOrgTest(t)
	ctx := uncheckedCtx()

	store.CreateOrg(ctx, &domain.Org{ID: "org-a", Name: "Org A", Slug: "org-a", Tier: domain.Free, OwnerID: userID})
	store.CreateOrg(ctx, &domain.Org{ID: "org-b", Name: "Org B", Slug: "org-b", Tier: domain.Free, OwnerID: userID})
	store.AddOrgMember(ctx, &domain.OrgMember{OrgID: "org-a", UserID: userID, Role: domain.OrgRoleOwner, AddedBy: userID})
	store.AddOrgMember(ctx, &domain.OrgMember{OrgID: "org-b", UserID: userID, Role: domain.OrgRoleDeveloper, AddedBy: userID})

	orgs, err := store.FindOrgsByUser(ctx, userID)
	if err != nil {
		t.Fatalf("FindOrgsByUser: %v", err)
	}
	if len(orgs) != 2 {
		t.Errorf("expected 2 orgs, got %d", len(orgs))
	}
	// Studio gates its controls on the caller's role in each org; the listing
	// is where it reads it (EXC-555: owners were shown "developers and above").
	roles := map[string]string{}
	for _, org := range orgs {
		roles[org.ID] = org.Role
	}
	if roles["org-a"] != domain.OrgRoleOwner || roles["org-b"] != domain.OrgRoleDeveloper {
		t.Errorf("roles = %v, want org-a owner and org-b developer", roles)
	}
}

func TestOrgMemberCRUD(t *testing.T) {
	store, userID := setupOrgTest(t)
	ctx := uncheckedCtx()

	bobID := testutil.FixtureToken("bob-id")
	store.CreateUser(ctx, &domain.User{
		ID: bobID, Username: testutil.FixtureToken("bob"), Email: "bob@test.com",
		PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true,
	})

	store.CreateOrg(ctx, &domain.Org{ID: "org-m", Name: "Members", Slug: "members", Tier: domain.Free, OwnerID: userID})
	store.AddOrgMember(ctx, &domain.OrgMember{OrgID: "org-m", UserID: userID, Role: domain.OrgRoleOwner, AddedBy: userID})

	if err := store.AddOrgMember(ctx, &domain.OrgMember{OrgID: "org-m", UserID: bobID, Role: domain.OrgRoleDeveloper, AddedBy: bobID}); err != nil {
		t.Fatalf("AddOrgMember: %v", err)
	}

	members, err := store.ListOrgMembers(ctx, "org-m")
	if err != nil {
		t.Fatalf("ListOrgMembers: %v", err)
	}
	if len(members) != 2 {
		t.Errorf("expected 2 members, got %d", len(members))
	}

	m, err := store.GetOrgMember(ctx, "org-m", bobID)
	if err != nil {
		t.Fatalf("GetOrgMember: %v", err)
	}
	if m.Role != domain.OrgRoleDeveloper {
		t.Errorf(testRoleFmt, m.Role)
	}
	if m.Email != "bob@test.com" {
		t.Errorf("email: got %q", m.Email)
	}

	store.UpdateOrgMemberRole(ctx, storage.MemberChange{OrgID: "org-m", ActorID: userID, UserID: bobID}, domain.OrgRoleAdmin)
	m2, _ := store.GetOrgMember(ctx, "org-m", bobID)
	if m2.Role != domain.OrgRoleAdmin {
		t.Errorf("updated role: got %q", m2.Role)
	}

	store.RemoveOrgMember(ctx, storage.MemberChange{OrgID: "org-m", ActorID: userID, UserID: bobID})
	members2, _ := store.ListOrgMembers(ctx, "org-m")
	if len(members2) != 1 {
		t.Errorf("expected 1 member after remove, got %d", len(members2))
	}
}

func TestProjectMemberCRUD(t *testing.T) {
	store, userID := setupOrgTest(t)
	ctx := uncheckedCtx()

	charlieID := testutil.FixtureToken("charlie-id")
	charlieUser := testutil.FixtureToken("charlie")
	store.CreateUser(ctx, &domain.User{
		ID: charlieID, Username: charlieUser, Email: "charlie@test.com",
		PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true,
	})

	store.CreateOrg(ctx, &domain.Org{ID: "org-p", Name: "ProjOrg", Slug: "proj-org", Tier: domain.Free, OwnerID: userID})

	if err := store.Create(instanceRow(testMyProject, "org-p")); err != nil {
		t.Fatalf("create the project the member joins: %v", err)
	}
	if err := store.AddProjectMember(ctx, &domain.ProjectMember{
		ProjectID: testMyProject, OrgID: "org-p", UserID: charlieID, Role: domain.ProjectRoleEditor, AddedBy: charlieID,
	}); err != nil {
		t.Fatalf("AddProjectMember: %v", err)
	}

	members, err := store.ListProjectMembers(ctx, testMyProject)
	if err != nil {
		t.Fatalf("ListProjectMembers: %v", err)
	}
	if len(members) != 1 {
		t.Errorf("expected 1 member, got %d", len(members))
	}

	m, _ := store.GetProjectMember(ctx, testMyProject, charlieID)
	if m.Role != domain.ProjectRoleEditor {
		t.Errorf(testRoleFmt, m.Role)
	}
	if m.Username != charlieUser {
		t.Errorf("username: got %q", m.Username)
	}

	store.UpdateProjectMemberRole(ctx, testMyProject, charlieID, domain.ProjectRoleViewer, userID)
	m2, _ := store.GetProjectMember(ctx, testMyProject, charlieID)
	if m2.Role != domain.ProjectRoleViewer {
		t.Errorf("updated role: got %q", m2.Role)
	}

	store.RemoveProjectMember(ctx, testMyProject, charlieID)
	members2, _ := store.ListProjectMembers(ctx, testMyProject)
	if len(members2) != 0 {
		t.Errorf("expected 0 members after remove, got %d", len(members2))
	}
}

func TestPendingInvites(t *testing.T) {
	store, userID := setupOrgTest(t)
	ctx := uncheckedCtx()

	store.CreateOrg(ctx, &domain.Org{ID: testOrgInv, Name: "Invites", Slug: "invites", Tier: domain.Free, OwnerID: userID})

	expires := &domain.FlexTime{Time: time.Now().Add(time.Hour)}
	if err := store.CreatePendingInvite(ctx, &domain.PendingInvite{
		OrgID: testOrgInv, Email: testNewGuyEmail, Role: "developer", InvitedBy: userID,
		TokenHash: "hash-1", ExpiresAt: expires,
	}); err != nil {
		t.Fatalf("CreatePendingInvite: %v", err)
	}
	if err := store.CreatePendingInvite(ctx, &domain.PendingInvite{
		OrgID: testOrgInv, Email: "tokenless@test.com", Role: "viewer", InvitedBy: userID,
	}); err == nil {
		t.Error("an invite without a token hash and expiry must be refused")
	}

	invite, err := store.FindPendingInviteByToken(ctx, "hash-1", time.Now())
	if err != nil {
		t.Fatalf("FindPendingInviteByToken: %v", err)
	}
	if invite.Role != "developer" || invite.ExpiresAt == nil {
		t.Errorf("invite = %+v", invite)
	}
	if _, err := store.FindPendingInviteByToken(ctx, "hash-1", time.Now().Add(2*time.Hour)); !errors.Is(err, storage.ErrInviteInvalid) {
		t.Errorf("an expired invite must read as invalid, got %v", err)
	}

	listed, _ := store.ListPendingInvites(ctx, testOrgInv)
	if len(listed) != 1 {
		t.Errorf("expected 1 listed invite, got %d", len(listed))
	}

	if err := store.DeletePendingInvite(ctx, "another-org", invite.ID); !errors.Is(err, storage.ErrInviteInvalid) {
		t.Errorf("another org's id removes nothing, got %v", err)
	}
	if err := store.DeletePendingInvite(ctx, testOrgInv, invite.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.FindPendingInviteByToken(ctx, "hash-1", time.Now()); !errors.Is(err, storage.ErrInviteInvalid) {
		t.Errorf("a deleted invite must read as invalid, got %v", err)
	}
}

func TestDuplicateOrgSlug(t *testing.T) {
	store, userID := setupOrgTest(t)
	ctx := uncheckedCtx()

	store.CreateOrg(ctx, &domain.Org{ID: "org-1", Name: "First", Slug: "same-slug", Tier: domain.Free, OwnerID: userID})
	err := store.CreateOrg(ctx, &domain.Org{ID: "org-2", Name: "Second", Slug: "same-slug", Tier: domain.Free, OwnerID: userID})
	if err == nil {
		t.Error("expected error for duplicate slug")
	}
}

func TestMigrationVersion(t *testing.T) {
	store := testStore(t)

	version, dirty, err := store.MigrationVersion()
	if err != nil {
		t.Fatalf("MigrationVersion: %v", err)
	}
	if dirty {
		t.Error("migration should not be dirty after clean init")
	}
	if version == 0 {
		t.Error("migration version should be > 0")
	}
}

func TestFindByOwnerEmpty(t *testing.T) {
	store := testStore(t)

	result, err := store.FindByOwner("no-such-owner")
	if err != nil {
		t.Fatalf("FindByOwner: %v", err)
	}
	if len(result) != 0 {
		t.Errorf("expected 0 results, got %d", len(result))
	}
}

// TestTokenProjectBindingRoundTrip: a PAT's project binding and scopes must
// survive the store, otherwise RequireProjectAccess cannot enforce them.
func TestTokenProjectBindingRoundTrip(t *testing.T) {
	store := testStore(t)
	ctx := uncheckedCtx()

	store.CreateUser(ctx, &domain.User{ID: "bu1", Username: testutil.FixtureToken("bounduser"), Email: "b@t.com", Role: "user", Active: true})
	tok := &domain.AccessToken{
		TokenHash: "boundhash", TokenPrefix: "bound_______", UserID: "bu1", Name: "ci",
		Scopes: "read", ProjectID: testMyProject,
	}
	if err := store.CreateToken(ctx, tok); err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	got, err := store.FindByTokenHash(ctx, "boundhash")
	if err != nil || got == nil {
		t.Fatalf("FindByTokenHash: %v %v", got, err)
	}
	if got.ProjectID != testMyProject || got.Scopes != "read" {
		t.Errorf("binding lost: projectId=%q scopes=%q", got.ProjectID, got.Scopes)
	}
	listed, _ := store.ListTokensByUser(ctx, "bu1")
	if len(listed) != 1 || listed[0].ProjectID != testMyProject {
		t.Errorf("list dropped the binding: %+v", listed)
	}
}
