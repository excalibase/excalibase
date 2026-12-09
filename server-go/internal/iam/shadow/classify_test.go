package shadow

import (
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/iam/decision"
)

func allowed() decision.Decision { return decision.Decision{Allowed: true} }

func refused(status int) decision.Decision { return decision.Decision{Status: status} }

func TestClassifyComparesTheDecisionWithWhatTheRequestGot(t *testing.T) {
	cases := []struct {
		name   string
		answer decision.Decision
		status int
		want   Direction
		kind   Kind
	}{
		{"both let it through", allowed(), http.StatusOK, DirectionBothAllow, KindCompared},
		{"a handler error is still a let through", allowed(), http.StatusConflict, DirectionBothAllow, KindCompared},
		{"a hijacked connection reports no status", allowed(), 0, DirectionBothAllow, KindCompared},
		{"a redirect is a let through", allowed(), http.StatusFound, DirectionBothAllow, KindCompared},
		{"both refuse the same way", refused(http.StatusNotFound), http.StatusNotFound, DirectionBothRefuse, KindCompared},
		{"both refuse a different way", refused(http.StatusNotFound), http.StatusForbidden, DirectionStatusDiffers, KindCompared},
		{"an anonymous 401", refused(http.StatusUnauthorized), http.StatusUnauthorized, DirectionBothRefuse, KindCompared},
		{"policy would let a request through that was refused", allowed(), http.StatusForbidden, DirectionDecisionAllows, KindCompared},
		{"policy would refuse a request that was served", refused(http.StatusForbidden), http.StatusOK, DirectionDecisionRefuses, KindCompared},
		{"policy would refuse a request a handler rejected as bad", refused(http.StatusNotFound), http.StatusBadRequest, DirectionDecisionRefuses, KindCompared},
		{"a rate limit is not an authorisation answer", allowed(), http.StatusTooManyRequests, "", KindSkippedStatus},
		{"a server error is not an authorisation answer", refused(http.StatusForbidden), http.StatusInternalServerError, "", KindSkippedStatus},
		{"a body limit is not an authorisation answer", allowed(), http.StatusRequestEntityTooLarge, "", KindSkippedStatus},
		{"a lookup that could not answer is skipped", decision.Decision{Status: http.StatusServiceUnavailable, Reason: decision.ReasonLookupUnavailable}, http.StatusOK, "", KindSkippedUnavailable},
		{"a capability gate answer is not this function's", decision.Decision{OutOfScope: true, Status: http.StatusForbidden}, http.StatusOK, "", KindSkippedOutOfScope},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kind, direction := classify(tc.answer, tc.status)
			if kind != tc.kind || direction != tc.want {
				t.Fatalf("classify = (%q, %q), want (%q, %q)", kind, direction, tc.kind, tc.want)
			}
		})
	}
}

func TestOnlyDifferingDirectionsAreMismatches(t *testing.T) {
	for direction, want := range map[Direction]bool{
		DirectionBothAllow: false, DirectionBothRefuse: false,
		DirectionDecisionAllows: true, DirectionDecisionRefuses: true, DirectionStatusDiffers: true,
	} {
		if got := direction.Mismatch(); got != want {
			t.Errorf("%s: Mismatch() = %v, want %v", direction, got, want)
		}
	}
}
