package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"log"
	"os"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
	"github.com/go-chi/chi/v5"
)

// storageReapGrace is how long an object with no catalogue row is left alone
// before the sweep treats it as an abandoned upload. It must outlast a signed
// URL plus the round trip a client needs to confirm; STORAGE_REAP_GRACE (a Go
// duration, e.g. "6h") raises it for operators whose clients take longer. An
// unparseable value is fatal rather than silently replaced — an operator who
// set it meant it.
func storageReapGrace() time.Duration {
	raw := os.Getenv("STORAGE_REAP_GRACE")
	if raw == "" {
		return storagesvc.DefaultUnconfirmedGrace
	}
	grace, err := time.ParseDuration(raw)
	if err != nil || grace <= 0 {
		log.Fatalf("STORAGE_REAP_GRACE must be a positive Go duration, got %q", raw)
	}
	return grace
}

// startStorageReaper boots the sweep that deletes objects which reached the
// blob plane but were never confirmed. They carry no catalogue row, so quota
// accounting cannot see them and no other path can even name them: without
// this sweep a caller could take an upload URL, PUT to it, never confirm, and
// repeat, without ever meeting a limit.
//
// Returns nil when storage is not configured — there is no blob plane to
// sweep, so the sweep does not exist rather than running and failing. Cloud
// replicas elect a leader on their own advisory key so only one sweeps.
func startStorageReaper(cfg config.AppConfig, sqlStore storage.PlatformStore, storageSvc *storagesvc.Service, older service.RemovalGate) (*service.StorageReaper, func()) {
	noop := func() {
		// nothing started, nothing to stop
	}
	if storageSvc == nil {
		return nil, noop
	}
	lock := leaderLock(sqlStore, storageReapLockID)
	grace := storageReapGrace()
	reaper := service.NewStorageReaper(service.StorageReaperConfig{
		Storage: storageSvc,
		Lock:    lock,
		Grace:   grace,
		Older:   older,
	})
	reaper.Start(context.Background())
	log.Printf("Storage reaper started (every %s; unconfirmed uploads collected after %s)",
		service.DefaultStorageReapInterval, grace)
	return reaper, reaper.Stop
}

// mountAppStorage serves a project's buckets to its app users (EXC-560): a
// project JWT, the bucket's access rule for its role, and CORS from the
// project's own allowlist.
func mountAppStorage(r *chi.Mux, sqlStore storage.OrgStore, store storage.InstanceStore, d *handlerDeps) {
	if d.fnHandler == nil {
		return
	}
	cors, _ := sqlStore.(storage.ProjectCorsStore)
	endUsers := handler.NewEndUserStorageHandler(d.storageHandler, d.fnHandler, cors)
	r.Route("/storage/v1/{projectId}", func(r chi.Router) {
		r.Use(custommw.TenantContext)
		// The token is judged before the project is looked up (EXC-1209).
		endUsers.RoutesThen(r, custommw.RequireServableProject(store, d.orgGuard), d.activity)
	})
}

// buildStorageService constructs the storage service on the customer file
// store (STORAGE_*), a bucket and key apart from backups (EXC-560). Without
// it we return nil and main.go skips mounting the /storage routes. Quota
// defaults match what's documented in OPERATOR.md / values-prod.yaml.
func buildStorageService(cfg config.AppConfig, sqlStore storagesvc.BucketStore) *storagesvc.Service {
	files := cfg.FileStorage
	if files.AccessKeyID == "" || files.SecretAccessKey == "" || files.Endpoint == "" || files.Bucket == "" {
		log.Printf("INFO: file storage (STORAGE_*) not configured, storage feature disabled")
		return nil
	}
	r2, err := storagesvc.NewR2Client(storagesvc.R2Config{
		AccessKeyID:      files.AccessKeyID,
		SecretAccessKey:  files.SecretAccessKey,
		Endpoint:         files.Endpoint,
		Region:           files.Region,
		Bucket:           files.Bucket,
		InternalEndpoint: files.InternalEndpoint,
	})
	if err != nil {
		log.Printf("WARN: R2 client init failed: %v", err)
		return nil
	}
	// Per-tier quotas — kept here rather than in config.AppConfig because
	// they're rarely changed and tied to product copy. Operators can
	// override via a v1.2 config knob if needed.
	tierQuotas := map[string]int64{
		"free":       1 * 1024 * 1024 * 1024,        // 1 GiB
		"standard":   50 * 1024 * 1024 * 1024,       // 50 GiB
		"enterprise": 1 * 1024 * 1024 * 1024 * 1024, // 1 TiB
	}
	signer, err := newStorageLinkSigner(cfg)
	if err != nil {
		log.Printf("WARN: storage links: %v; storage feature disabled", err)
		return nil
	}
	log.Printf("INFO: file storage configured; links are served from %s", storageLinkOrigin(cfg))
	svc := storagesvc.NewService(sqlStore, r2, tierQuotas)
	svc.SetLinkSigner(signer)
	return svc
}

// publicOriginSuffix is where STORAGE_PUBLIC_URL points on the platform: the
// older public links. The platform's own origin is what is before it.
const publicOriginSuffix = "/storage/v1/public-origin"

// storageLinkOrigin is the origin every customer link names (EXC-1076): the
// platform's own address, never the object store's. A single host names it in
// STORAGE_PUBLIC_URL (with its edge port when moved); otherwise it is the
// platform's public base address.
func storageLinkOrigin(cfg config.AppConfig) string {
	if origin, ok := strings.CutSuffix(strings.TrimRight(cfg.StoragePublicURL, "/"), publicOriginSuffix); ok && origin != "" {
		return origin
	}
	return strings.TrimRight(cfg.PublicBaseURL, "/")
}

// newStorageLinkSigner derives the links' key from the store's own secret, which
// every replica holds and which changes when the store's credentials rotate (a
// link lives five minutes). It is one-way: a link never exposes the secret.
func newStorageLinkSigner(cfg config.AppConfig) (*storagesvc.LinkSigner, error) {
	mac := hmac.New(sha256.New, []byte(cfg.FileStorage.SecretAccessKey))
	mac.Write([]byte("excalibase-storage-links-v1"))
	return storagesvc.NewLinkSigner(storageLinkOrigin(cfg), mac.Sum(nil))
}
