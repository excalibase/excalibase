package enforce

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/excalibase/provisioning-poc/internal/overbreak"
)

// The labels are fixed words: the verdict, the reason of the decision and nothing from the request.
var enforced = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "excalibase_iam_enforce_total",
	Help: "Requests the IAM gate judged was on, by verdict and reason.",
}, []string{"verdict", "reason"})

func count(outcome Outcome) {
	enforced.WithLabelValues(string(outcome.Verdict), string(outcome.Reason)).Inc()
}

const (
	contentType = "application/json"
	retryAfter  = "5"
)

// refusalBodies are the words of each refusal; none names a route, an id or why.
var refusalBodies = map[int]string{
	http.StatusUnauthorized:       `{"error":"unauthenticated"}`,
	http.StatusNotFound:           `{"error":"not found"}`,
	http.StatusServiceUnavailable: `{"error":"service temporarily unavailable","code":"unavailable"}`,
}

const forbiddenBody = `{"error":"You do not have permission to do this with this sign-in, token or key.","code":"forbidden"}`

func refuse(w http.ResponseWriter, status int) {
	body, known := refusalBodies[status]
	if !known {
		status, body = http.StatusForbidden, forbiddenBody
	}
	w.Header().Set("Content-Type", contentType)
	if status == http.StatusServiceUnavailable {
		overbreak.NothingRan(w)
		w.Header().Set("Retry-After", retryAfter)
	}
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}
