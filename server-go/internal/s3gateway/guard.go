package s3gateway

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/sigv4"
)

// Failure budgets: a network gets this many failed signatures in a window
// before further requests from it are slowed down for the rest of it, and an
// access key id gets as many failures naming it before its failing requests
// are answered as slowed down too. Only the network budget ever refuses a
// request before its signature is checked; a request that verifies is never
// refused for the key it names, or anyone could lock a known key id's owner
// out by sending bad signatures in its name.
const (
	defaultNetworkFailures = 60
	defaultKeyFailures     = 200
	failureWindow          = 5 * time.Minute
)

// Failures bounds how many requests with bad signatures a network or an
// access key id may make. A request is counted against its network when it
// arrives and given back when its signature is good, so a client that never
// fails never spends. Budgets live in this process: each replica holds its own.
type Failures struct {
	network *ratelimit.Limiter
	key     *ratelimit.Limiter
}

// NewFailures builds the budgets on counter; limits of 0 take the defaults.
func NewFailures(counter ratelimit.Counter, perNetwork, perKey int) *Failures {
	if perNetwork <= 0 {
		perNetwork = defaultNetworkFailures
	}
	if perKey <= 0 {
		perKey = defaultKeyFailures
	}
	return &Failures{
		network: ratelimit.NewLimiter(counter, "s3gw-net", perNetwork, failureWindow),
		key:     ratelimit.NewLimiter(counter, "s3gw-key", perKey, failureWindow),
	}
}

// attempt is one counted request.
type attempt struct {
	failures   *Failures
	network    string
	networkHit ratelimit.Result
}

// begin counts a request against its network. It refuses when the budget is
// spent, or when the counter cannot say: a guard that cannot count lets
// nothing through.
func (f *Failures) begin(ctx context.Context, network string) (*attempt, bool) {
	hit, err := f.network.Take(ctx, network)
	if err != nil || !hit.Allowed {
		return nil, false
	}
	return &attempt{failures: f, network: network, networkHit: hit}, true
}

// succeeded gives the network's hit back.
func (a *attempt) succeeded(ctx context.Context) {
	_ = a.failures.network.Refund(ctx, a.network, a.networkHit)
}

// keyFailed spends the named key's budget for a request that failed its
// signature, and says whether the key still has budget.
func (a *attempt) keyFailed(ctx context.Context, accessKeyID string) bool {
	if accessKeyID == "" {
		return true
	}
	hit, err := a.failures.key.Take(ctx, accessKeyID)
	return err == nil && hit.Allowed
}

// claimedKeyID reads the access key id an Authorization header names, before
// anything is verified; it is only ever used as a counter's key.
func claimedKeyID(r *http.Request) string {
	header := r.Header.Get("Authorization")
	_, rest, ok := strings.Cut(header, "Credential=")
	if !ok {
		return ""
	}
	id, _, _ := strings.Cut(rest, "/")
	if len(id) > 64 {
		return ""
	}
	return id
}

// isAuthFailure is whether an error is the signature's fault, as opposed to
// a key that is good but may not do this, or a platform that cannot say.
func isAuthFailure(err error) bool {
	s3err, ok := err.(*sigv4.Error)
	if !ok {
		return false
	}
	return s3err.Code == "AuthorizationHeaderMalformed" || s3err.Code == "RequestTimeTooSkewed" ||
		(s3err.Code == "AccessDenied" && s3err.Message == sigv4.ErrDenied.Message)
}
