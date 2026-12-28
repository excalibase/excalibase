package auth

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/excalibase/provisioning-poc/internal/clientaddr"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// AccessKeyLookup is implemented by token lookups that can find an access key
// by its public ID. Optional, like LastUsedRecorder: a lookup without it
// authenticates legacy tokens only and refuses every access key.
type AccessKeyLookup interface {
	FindByAccessKeyID(ctx context.Context, keyID string) (*domain.AccessToken, error)
}

// FailureGuard bounds failed access-key attempts. Failed counts one and says
// whether the caller is still inside its budget; it is never called for a key
// that verified, so a valid key spends nothing and cannot be locked out by
// someone else's failures.
type FailureGuard interface {
	Failed(ctx context.Context, addr string) (allowed bool)
}

// KeyFailureGuard is a FailureGuard over a shared ratelimit.Counter, keyed by
// client address.
type KeyFailureGuard struct{ limiter *ratelimit.Limiter }

// KeyFailureWindow is how long a failure budget lasts; it is also the
// Retry-After a throttled caller is told.
const KeyFailureWindow = time.Minute

// NewKeyFailureGuard allows limit failures per address per window.
func NewKeyFailureGuard(counter ratelimit.Counter, limit int, window time.Duration) *KeyFailureGuard {
	return &KeyFailureGuard{limiter: ratelimit.NewLimiter(counter, "access-key-failure", limit, window)}
}

// Failed spends one failure of addr's budget. A counter that cannot count
// refuses: the request was failing already, so nothing legitimate is lost.
func (g *KeyFailureGuard) Failed(ctx context.Context, addr string) bool {
	allowed, err := g.limiter.Allow(ctx, addr)
	return err == nil && allowed
}

// dummySecretHash is compared against when no row matches the presented ID,
// so an unknown ID costs the same hash and compare as a wrong secret.
var dummySecretHash = HashAccessKeySecret("no access key has this secret")

// resolveAccessKey returns the stored key when raw names an active key and
// carries its secret, and nil when anything is wrong: malformed, unknown,
// revoked or a wrong secret. The failures are not told apart to the caller;
// known says only that a stored key has the presented ID, for the failure audit. A non-nil error
// means the database could not answer.
func resolveAccessKey(ctx context.Context, lookup TokenLookup, raw string) (token *domain.AccessToken, known bool, err error) {
	keyID, secret, ok := ParseAccessKey(raw)
	finder, canFind := lookup.(AccessKeyLookup)
	if !ok || !canFind {
		return nil, false, nil
	}
	token, err = storage.Within(ctx, lookupTimeout, func(ctx context.Context) (*domain.AccessToken, error) {
		return finder.FindByAccessKeyID(ctx, keyID)
	})
	if storage.IsUnavailable(err) {
		return nil, false, err
	}
	stored, withPolicy := dummySecretHash, false
	if token != nil && err == nil {
		stored, withPolicy = token.SecretHash, token.HasKeyPolicy()
	}
	verified := verifyKeySecret(secret, stored, withPolicy)
	if token == nil || err != nil || !verified || token.IsRevoked() {
		return nil, token != nil && err == nil, nil
	}
	return token, true, nil
}

// ExtractAuthGuarded is ExtractAuth that also throttles failed access-key
// attempts through guard (nil disables throttling).
func ExtractAuthGuarded(lookup TokenLookup, guard FailureGuard) func(http.Handler) http.Handler {
	return ExtractAuthRecorded(lookup, guard, nil)
}

// ExtractAuthRecorded is ExtractAuthGuarded that also tells recorder about
// each refused access key (nil records nothing).
func ExtractAuthRecorded(lookup TokenLookup, guard FailureGuard, recorder FailedKeyRecorder) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			if raw := extractRawToken(r); raw != "" {
				var err error
				var failure *keyFailure
				if ctx, failure, err = authenticateRaw(ctx, lookup, raw); err != nil {
					writeUnavailable(w)
					return
				}
				if failure != nil && refusedFailure(w, r, guard, recorder, raw, failure.known) {
					return
				}
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// refusedFailure records a refused key and answers 429 once its network is
// over the failure budget. It reports whether it answered.
func refusedFailure(w http.ResponseWriter, r *http.Request, guard FailureGuard, recorder FailedKeyRecorder, raw string, known bool) bool {
	addr := clientaddr.Network(clientaddr.FromRequest(r))
	if recorder != nil {
		keyID, _, _ := ParseAccessKey(raw)
		recorder.Record(r.Context(), keyID, addr, known)
	}
	if guard != nil && !guard.Failed(r.Context(), addr) {
		writeTooManyFailures(w)
		return true
	}
	return false
}

func writeTooManyFailures(w http.ResponseWriter) {
	w.Header().Set(headerContentType, contentTypeJSON)
	w.Header().Set("Retry-After", strconv.Itoa(int(KeyFailureWindow/time.Second)))
	w.WriteHeader(http.StatusTooManyRequests)
	_, _ = w.Write([]byte(`{"error":"too many failed attempts","code":"rate_limited"}` + "\n"))
}
