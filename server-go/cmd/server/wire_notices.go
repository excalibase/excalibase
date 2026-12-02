package main

import (
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/banner"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/go-chi/chi/v5"
)

// wireNotices builds the Studio notice banner (EXC-950) over the platform
// database. The admin routes ride the console's gate; the read route is for
// every signed-in user. Nothing here depends on the deployment mode, so a
// single host serves the banner as a cluster does.
func wireNotices(sqlStore storage.PlatformStore) *handler.NoticeHandler {
	return handler.NewNoticeHandler(banner.NewService(postgres.NewNotices(sqlStore.DB()), sqlStore))
}

// mountNotices mounts /api/notices for any signed-in user.
func mountNotices(r *chi.Mux, d *handlerDeps) {
	if d.noticeHandler == nil {
		return
	}
	r.Route("/api/notices", func(r chi.Router) {
		r.Use(auth.RequireAuth)
		d.noticeHandler.ReadRoutes(r)
	})
}
