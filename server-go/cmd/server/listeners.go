package main

import (
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/clientaddr"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/httplimit"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
)

// newListeners serves one router twice. The public listener is the edge's:
// it believes X-Forwarded-For from TrustedProxyCIDRs. The internal one is for
// in-cluster callers and keys on the TCP peer alone.
func newListeners(cfg config.AppConfig, router http.Handler) (public, internal *http.Server) {
	public = &http.Server{
		Addr:              ":" + cfg.PublicPort,
		Handler:           clientaddr.Middleware(cfg.TrustedProxyCIDRs)(router),
		ReadHeaderTimeout: httplimit.HeaderTime,
		MaxHeaderBytes:    httplimit.HeaderBytes,
	}
	internal = &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           clientaddr.Middleware(nil)(custommw.MarkInternalListener(router)),
		ReadHeaderTimeout: httplimit.HeaderTime,
		MaxHeaderBytes:    httplimit.HeaderBytes,
	}
	return public, internal
}
