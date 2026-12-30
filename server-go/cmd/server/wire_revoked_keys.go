package main

import (
	"context"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/revokedkeys"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
	"github.com/go-chi/chi/v5"
)

// revokedKeyLists holds the one list of each platform store: the SDK key routes
// that add to it and the token check that reads it must share its memory.
var revokedKeyLists sync.Map

// firstListRead is how long a new copy waits for the list before it starts.
const firstListRead = 2 * time.Second

// longestKeyTokenLife is the access lifetime installs had before it was
// shortened: a token signed then may outlive the configured one, so revoked keys
// are read at least this far back.
const longestKeyTokenLife = time.Hour

// revokedKeyList is this copy's revoked API key list (EXC-1221), kept current
// from its first use. A row lives as long as the longest access token the
// platform is told of.
func revokedKeyList(cfg config.AppConfig, sqlStore storage.PlatformStore) *revokedkeys.List {
	if sqlStore == nil {
		return nil
	}
	list := revokedkeys.New(sqlStore, max(cfg.SigningKeyAccessTTL, longestKeyTokenLife))
	held, running := revokedKeyLists.LoadOrStore(sqlStore, list)
	if !running {
		list.Start(context.Background(), firstListRead)
	}
	return held.(*revokedkeys.List)
}

// buildListedSDKKeyManager is the SDK key client whose revokes reach the list.
func buildListedSDKKeyManager(cfg config.AppConfig, vc vaultclient.VaultClient, sqlStore storage.PlatformStore) handler.SDKKeyManager {
	return revokedkeys.Recording(buildSDKKeyManager(cfg, vc), revokedKeyList(cfg, sqlStore))
}

// mountRevokedKeys serves the list to the engine and takes ended sign-ins from
// the auth service, each to its service token only.
func mountRevokedKeys(r chi.Router, d *handlerDeps) {
	if d.fnHandler == nil || d.fnHandler.RevokedKeys() == nil {
		return
	}
	r.With(auth.RequireAuth, custommw.RequireCapability(custommw.ProjectInfoCapability())).
		Get("/api/revoked-api-keys", handler.RevokedKeys(d.fnHandler.RevokedKeys()))
	r.With(auth.RequireAuth, custommw.RequireCapability(custommw.EndSessionsCapability())).
		Post("/api/ended-sessions", handler.EndSessions(d.fnHandler.RevokedKeys()))
}
