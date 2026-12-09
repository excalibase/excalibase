package sigv4

import (
	"context"
	"encoding/hex"
	"errors"
	"net/url"
	"strings"
)

// Check is everything needed to decide whether a signature is a key's, and
// nothing that lets the decider sign anything: the canonical request the
// client signed, and the scope and signature it claims.
type Check struct {
	AccessKeyID      string `json:"accessKeyId"`
	ScopeDate        string `json:"scopeDate"`
	Region           string `json:"region"`
	AmzDate          string `json:"amzDate"`
	CanonicalRequest string `json:"canonicalRequest"`
	Signature        string `json:"signature"`
}

// Grant is a decider's yes: the signing key for the scope's day, which chunk
// signatures need, and whatever it knows about the key.
type Grant struct {
	SigningKey []byte
	Principal  any
}

// Authenticator answers a Check. ErrDenied, any *Error and ErrUnknownKey are
// answers; any other error means it could not tell, and the request is
// answered as unavailable.
type Authenticator func(ctx context.Context, check Check) (*Grant, error)

// ErrDenied is the one answer for an unknown key and a wrong signature, so a
// caller cannot tell which access key ids exist.
var ErrDenied = errDenied()

func (c Check) scope() string {
	return strings.Join([]string{c.ScopeDate, c.Region, scopeService, scopeTerminal}, "/")
}

// VerifyWithSecret recomputes the signature from the key's secret. It returns
// the day's signing key when the signature is right.
func VerifyWithSecret(secret string, check Check) ([]byte, bool) {
	key := signingKey(secret, check.ScopeDate, check.Region)
	stringToSign := strings.Join([]string{algorithm, check.AmzDate, check.scope(), sha256Hex([]byte(check.CanonicalRequest))}, "\n")
	if !signatureMatches(check.Signature, hmacSHA256(key, []byte(stringToSign))) {
		return nil, false
	}
	return key, true
}

// SecretAuthenticator checks signatures in process from secrets it can look up.
func SecretAuthenticator(lookup SecretLookup) Authenticator {
	return func(ctx context.Context, check Check) (*Grant, error) {
		secret, err := lookup(ctx, check.AccessKeyID)
		if errors.Is(err, ErrUnknownKey) {
			return nil, ErrDenied
		}
		if err != nil {
			return nil, err
		}
		key, ok := VerifyWithSecret(secret, check)
		if !ok {
			return nil, ErrDenied
		}
		return &Grant{SigningKey: key}, nil
	}
}

// Request reads back what the client signed: the method, the decoded path and
// the query. A decider that must act on the operation takes it from here, not
// from anything a relay says about it.
func (c Check) Request() (method, path string, query url.Values, err error) {
	lines := strings.Split(c.CanonicalRequest, "\n")
	if len(lines) < 3 || lines[0] == "" || !strings.HasPrefix(lines[1], "/") {
		return "", "", nil, errInvalidRequest("the canonical request is malformed")
	}
	if path, err = url.PathUnescape(lines[1]); err != nil {
		return "", "", nil, errInvalidRequest("the canonical request path is malformed")
	}
	if query, err = ParseQuery(lines[2]); err != nil {
		return "", "", nil, errInvalidRequest("the canonical request query is malformed")
	}
	return lines[0], path, query, nil
}

// ParseQuery reads a query the way the signature does: a '+' is a plus, not a
// space. Everything that acts on a signed query must read it through this, or
// it acts on a different query from the one that was signed.
func ParseQuery(raw string) (url.Values, error) {
	return url.ParseQuery(strings.ReplaceAll(raw, "+", "%2B"))
}

// SignWith is the signature a client holding secret puts on the check; it
// exists for tests and tools that play the client.
func (c Check) SignWith(secret string) string {
	stringToSign := strings.Join([]string{algorithm, c.AmzDate, c.scope(), sha256Hex([]byte(c.CanonicalRequest))}, "\n")
	return hex.EncodeToString(hmacSHA256(signingKey(secret, c.ScopeDate, c.Region), []byte(stringToSign)))
}
