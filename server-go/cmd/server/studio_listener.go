package main

import (
	"log"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/clientaddr"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/httplimit"
)

// withStudioListener adds Studio's listener, where the install has one, to those the server opens.
func withStudioListener(cfg config.AppConfig, router http.Handler, listening ...*http.Server) []*http.Server {
	studio := newStudioListener(cfg, router)
	if studio == nil {
		return listening
	}
	log.Printf("Studio listener (no public Studio address) on %s", studio.Addr)
	return append(listening, studio)
}

// newStudioListener serves the Studio pod of an install that has no public
// Studio address (EXC-1121). It is neither the edge's listener nor the
// in-cluster one: no forwarded address is believed and no in-cluster route opens.
func newStudioListener(cfg config.AppConfig, router http.Handler) *http.Server {
	if cfg.StudioPort == "" {
		return nil
	}
	return &http.Server{
		Addr:              ":" + cfg.StudioPort,
		Handler:           clientaddr.Middleware(nil)(router),
		ReadHeaderTimeout: httplimit.HeaderTime,
		MaxHeaderBytes:    httplimit.HeaderBytes,
	}
}
