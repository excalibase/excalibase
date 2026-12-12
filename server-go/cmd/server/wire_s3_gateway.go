package main

import (
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/s3keys"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
	"github.com/go-chi/chi/v5"
)

// newS3GatewayHandler answers the S3 gateway process (EXC-630, ADR 0044); it
// exists only where there are keys to answer for and storage to read.
func newS3GatewayHandler(keys *s3keys.Service, storageSvc *storagesvc.Service, storage *handler.StorageHandler) *handler.S3GatewayHandler {
	if keys == nil || storageSvc == nil || storage == nil {
		return nil
	}
	return handler.NewS3GatewayHandler(keys, storageSvc).WithTiers(storage.TierFor)
}

// mountS3GatewayRoutes serves the gateway's calls while the s3 flag is on, to
// its service token alone and on the in-cluster listener only, so a leaked
// token is no use from the internet; off, the routes do not exist.
func mountS3GatewayRoutes(r chi.Router, d *handlerDeps) {
	if d.s3GatewayHandler == nil {
		return
	}
	r.Group(func(r chi.Router) {
		r.Use(features.Require(d.features, features.S3))
		r.Use(custommw.RequireInternalListener)
		r.Use(handler.S3GatewayGate())
		d.s3GatewayHandler.Routes(r)
	})
}
