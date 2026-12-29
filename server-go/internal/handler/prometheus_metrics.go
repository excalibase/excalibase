package handler

import (
	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// RegisterPrometheusHandler mounts /metrics for Prometheus scraping. It answers
// GET and HEAD only; the caller decides which listener may reach it.
func RegisterPrometheusHandler(r chi.Router) {
	scrape := promhttp.Handler()
	r.Get("/metrics", scrape.ServeHTTP)
	r.Head("/metrics", scrape.ServeHTTP)
}
