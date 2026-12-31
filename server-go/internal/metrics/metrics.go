// Package metrics defines the custom Prometheus collectors exposed by the
// control plane on /metrics. Collectors register on the default registry via
// promauto, so promhttp.Handler() surfaces them alongside the Go runtime
// metrics without any extra wiring.
package metrics

import (
	"math"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	dto "github.com/prometheus/client_model/go"
)

var (
	// httpRequests counts every processed HTTP request, labeled by the matched
	// chi route pattern, method and response status.
	httpRequests = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "excalibase_http_requests_total",
			Help: "Total HTTP requests processed, labeled by route, method and status.",
		},
		[]string{"route", "method", "status"},
	)

	// provisionDuration tracks how long the database provisioning flow takes,
	// split by outcome so success and failure latencies stay distinguishable.
	provisionDuration = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "excalibase_provision_duration_seconds",
			Help:    "Duration of database provisioning operations in seconds.",
			Buckets: prometheus.ExponentialBuckets(1, 2, 10), // ~1s .. ~1024s
		},
		[]string{"result"},
	)

	// natsConnected is 1 while a named platform client holds a live NATS
	// connection and 0 while it is disconnected or still retrying. Reload
	// signals and policy-change events are only delivered while it is 1.
	natsConnected = promauto.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "excalibase_nats_connected",
			Help: "1 when the named platform client is connected to NATS, 0 otherwise.",
		},
		[]string{"client"},
	)

	// natsPublishDropped counts events a publisher could not put on the bus.
	// The label is the publisher, not the subject, which carries a project
	// id and would blow up cardinality.
	natsPublishDropped = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "excalibase_nats_publish_dropped_total",
			Help: "Events dropped because the NATS bus was not available.",
		},
		[]string{"publisher"},
	)

	// provisionErrors counts failed provisioning operations.
	provisionErrors = promauto.NewCounter(
		prometheus.CounterOpts{
			Name: "excalibase_provision_errors_total",
			Help: "Total number of failed database provisioning operations.",
		},
	)
)

// Middleware records one excalibase_http_requests_total sample per request,
// labeled by the matched chi route pattern, method and response status class. It is
// meant to sit early in the chain so it observes the status every downstream
// handler and middleware ultimately writes.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ww := chimw.NewWrapResponseWriter(w, r.ProtoMajor)
		next.ServeHTTP(ww, r)

		route := chi.RouteContext(r.Context()).RoutePattern()
		if route == "" {
			route = "unmatched"
		}
		status := ww.Status()
		if status == 0 {
			status = http.StatusOK // handler wrote a body without an explicit header
		}
		httpRequests.WithLabelValues(route, methodLabel(r.Method), statusLabel(status)).Inc()
	})
}

// methodLabel maps a request method onto a fixed set. Go accepts any token as
// a method, so the raw value is client-controlled and would mint a new series
// per distinct string.
func methodLabel(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
		http.MethodPatch, http.MethodDelete, http.MethodOptions:
		return method
	default:
		return "OTHER"
	}
}

// statusLabel reports the status class. A customer function chooses its own
// status code, so the exact value would mint up to ~900 series per route.
func statusLabel(status int) string {
	if status < 100 || status > 599 {
		return "other"
	}
	return strconv.Itoa(status/100) + "xx"
}

// ObserveProvision records the duration and outcome of a provisioning
// operation. Pass the error returned by the provision flow (nil on success);
// a non-nil err also increments excalibase_provision_errors_total.
func ObserveProvision(start time.Time, err error) {
	result := "success"
	if err != nil {
		result = "error"
		provisionErrors.Inc()
	}
	provisionDuration.WithLabelValues(result).Observe(time.Since(start).Seconds())
}

// SetNatsConnected records whether a named platform client currently has a
// usable NATS connection.
func SetNatsConnected(client string, connected bool) {
	value := 0.0
	if connected {
		value = 1.0
	}
	natsConnected.WithLabelValues(client).Set(value)
}

// NatsConnected reports the last recorded connection state for a client. It
// exists so a health check and a test can read the same value the gauge
// exposes, rather than a second copy of it.
func NatsConnected(client string) bool {
	var sample dto.Metric
	if err := natsConnected.WithLabelValues(client).Write(&sample); err != nil {
		return false
	}
	return sample.GetGauge().GetValue() == 1
}

// lookupRefusals counts requests refused because their caller's allowance for
// looking up ids this server does not hold was spent. It carries neither the id
// nor the address.
var lookupRefusals = promauto.NewCounterVec(
	prometheus.CounterOpts{
		Name: "excalibase_lookup_refusals_total",
		Help: "Requests refused because the allowance for looking up ids not held here was spent.",
	},
	[]string{"listener"},
)

// CountLookupRefusal records one refused lookup on the named listener.
func CountLookupRefusal(listener string) { lookupRefusals.WithLabelValues(listener).Inc() }

// LookupRefusals reads the count of refused lookups on the named listener.
func LookupRefusals(listener string) float64 {
	var sample dto.Metric
	if err := lookupRefusals.WithLabelValues(listener).Write(&sample); err != nil {
		return 0
	}
	return sample.GetCounter().GetValue()
}

// CountNatsPublishDropped records one event that never reached the bus.
func CountNatsPublishDropped(publisher string) {
	natsPublishDropped.WithLabelValues(publisher).Inc()
}

var (
	// backupCredentialsExpiry is when each project's temporary object-store
	// credential stops working. WAL archiving fails from that moment, so an
	// alert fires well before it (EXC-476).
	backupCredentialsExpiry = promauto.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "excalibase_backup_credentials_expiry_timestamp_seconds",
			Help: "Unix time at which the project's temporary backup credential expires.",
		},
		[]string{"project"},
	)

	backupLoginsOnOlderKey = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "excalibase_backup_logins_on_older_key",
		Help: "Backup logins the last renewal pass found signed with a key other than the current one; the older key may be deleted from the store when this is 0.",
	})

	// backupCredentialRenewals counts renewal attempts by outcome.
	backupCredentialRenewals = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "excalibase_backup_credential_renewals_total",
			Help: "Temporary backup credential renewals, by result (renewed or failed).",
		},
		[]string{"result"},
	)
)

// SetBackupLoginsOnOlderKey records how many logins a complete pass found derived from a key other
// than the current one.
func SetBackupLoginsOnOlderKey(n int) { setOlderKey(float64(n)) }

// ClearBackupLoginsOnOlderKey says the figure is unknown (NaN): this replica does not lead, or its last
// pass could not look at every login. Only a real 0 means the old key may be deleted.
func ClearBackupLoginsOnOlderKey() { setOlderKey(math.NaN()) }

func setOlderKey(value float64) {
	olderKeyLast.Store(math.Float64bits(value))
	backupLoginsOnOlderKey.Set(value)
}

// BackupLoginsOnOlderKey is the figure last published; NaN while unknown.
func BackupLoginsOnOlderKey() float64 { return math.Float64frombits(olderKeyLast.Load()) }

var olderKeyLast atomic.Uint64

// SetBackupCredentialsExpiry records when a project's backup credential expires.
func SetBackupCredentialsExpiry(project string, expires time.Time) {
	backupCredentialsExpiry.WithLabelValues(project).Set(float64(expires.Unix()))
}

// ForgetBackupCredentialsExpiry drops a project that no longer archives.
func ForgetBackupCredentialsExpiry(project string) {
	backupCredentialsExpiry.DeleteLabelValues(project)
}

// ResetBackupCredentialsExpiry drops every project: a pass re-exports what it
// sees, and a replica that stops leading exports nothing.
func ResetBackupCredentialsExpiry() {
	backupCredentialsExpiry.Reset()
}

// BackupCredentialsExpiryProjects lists the projects currently exported.
func BackupCredentialsExpiryProjects() []string {
	ch := make(chan prometheus.Metric, 64)
	go func() {
		backupCredentialsExpiry.Collect(ch)
		close(ch)
	}()
	var projects []string
	for metric := range ch {
		var sample dto.Metric
		if err := metric.Write(&sample); err != nil {
			continue
		}
		for _, label := range sample.GetLabel() {
			if label.GetName() == "project" {
				projects = append(projects, label.GetValue())
			}
		}
	}
	return projects
}

// CountBackupCredentialRenewal records one renewal attempt.
func CountBackupCredentialRenewal(renewed bool) {
	result := "failed"
	if renewed {
		result = "renewed"
	}
	backupCredentialRenewals.WithLabelValues(result).Inc()
}

// registrySweeps counts passes of the built-image sweep (EXC-540) by result:
// a pass that could read no repository it was given is failed, and keeps
// failing quietly otherwise.
var registrySweeps = promauto.NewCounterVec(
	prometheus.CounterOpts{
		Name: "excalibase_registry_sweeps_total",
		Help: "Passes of the built-image registry sweep, by result (swept or failed).",
	},
	[]string{"result"},
)

// CountRegistrySweep records one pass of the registry sweep.
func CountRegistrySweep(ok bool) {
	result := "failed"
	if ok {
		result = "swept"
	}
	registrySweeps.WithLabelValues(result).Inc()
}
