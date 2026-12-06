package main

import (
	"context"
	"log"
	"os"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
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
func startStorageReaper(cfg config.AppConfig, sqlStore storage.PlatformStore, storageSvc *storagesvc.Service) (*service.StorageReaper, func()) {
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
		r.Use(features.Require(d.features, features.AppStorage))
		r.Use(custommw.TenantContext)
		r.Use(custommw.RequireServableProject(store, d.orgGuard))
		r.Use(d.activity)
		endUsers.Routes(r)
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
		PublicURL:        cfg.StoragePublicURL,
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
	log.Printf("INFO: file storage configured (endpoint=%s bucket=%s)", files.Endpoint, files.Bucket)
	return storagesvc.NewService(sqlStore, r2, tierQuotas)
}
