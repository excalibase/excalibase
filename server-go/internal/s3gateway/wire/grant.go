package wire

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// GrantTTL is how long a grant authorises its one call.
const GrantTTL = 30 * time.Second

// Operation names a grant covers; the gateway and the control plane agree on
// them through these.
const (
	OpListBuckets       = "ListBuckets"
	OpHeadBucket        = "HeadBucket"
	OpBucketLocation    = "BucketLocation"
	OpListObjects       = "ListObjects"
	OpGetObject         = "GetObject"
	OpHeadObject        = "HeadObject"
	OpPutObject         = "PutObject"
	OpDeleteObject      = "DeleteObject"
	OpDeleteObjects     = "DeleteObjects"
	OpCreateMultipart   = "CreateMultipart"
	OpUploadPart        = "UploadPart"
	OpCompleteMultipart = "CompleteMultipart"
	OpAbortMultipart    = "AbortMultipart"
	OpListParts         = "ListParts"
	// OpMultipart is the upload id a multipart upload's start gives: it names
	// the upload for the later calls, and only its own key opens it.
	OpMultipart = "Multipart"
	// OpPutDone is the ticket a put's start gives, good to finish that upload.
	OpPutDone = "PutDone"
)

// TicketTTL is how long a put may take from its start to its confirmation; the
// store's own window for an unconfirmed upload is about as long.
const TicketTTL = time.Hour

// MultipartTTL is how long a multipart upload may stay open from its start.
const MultipartTTL = 24 * time.Hour

// ErrGrant is every reason a grant is not good: missing, forged, for another
// call, or expired. Callers get one answer for all of them.
var ErrGrant = errors.New("the grant does not cover this call")

// GrantClaims is what a grant vouches for: a verified signature from KeyID
// for Op on Bucket and Subject (the object key, or the list prefix), until
// Expires (unix seconds).
type GrantClaims struct {
	KeyID   string `json:"k"`
	Op      string `json:"o"`
	Bucket  string `json:"b,omitempty"`
	Subject string `json:"s,omitempty"`
	// Ref pins one upload to a put's ticket.
	Ref     string `json:"r,omitempty"`
	Expires int64  `json:"e"`
}

// SealGrant is "<base64url claims>.<hex hmac-sha256>" under key, which only
// the control plane can derive; the gateway carries it and cannot read or
// change it.
func SealGrant(key []byte, claims GrantClaims) string {
	payload, _ := json.Marshal(claims)
	encoded := base64.RawURLEncoding.EncodeToString(payload)
	return encoded + "." + grantMAC(key, encoded)
}

// OpenGrant accepts token only when its MAC is right under key, it has not
// expired at now, and it names exactly want (want.Expires is not compared).
func OpenGrant(key []byte, token string, want GrantClaims, now time.Time) error {
	_, err := openGrant(key, token, want, now, false)
	return err
}

// OpenGrantRef is OpenGrant for a token whose Ref the caller does not know
// beforehand (a multipart upload id): every other claim must match want, and
// the Ref it carries comes back.
func OpenGrantRef(key []byte, token string, want GrantClaims, now time.Time) (string, error) {
	return openGrant(key, token, want, now, true)
}

func openGrant(key []byte, token string, want GrantClaims, now time.Time, anyRef bool) (string, error) {
	encoded, mac, ok := strings.Cut(token, ".")
	if !ok || len(key) == 0 || !hmac.Equal([]byte(mac), []byte(grantMAC(key, encoded))) {
		return "", ErrGrant
	}
	payload, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return "", ErrGrant
	}
	var got GrantClaims
	if json.Unmarshal(payload, &got) != nil || now.Unix() >= got.Expires {
		return "", ErrGrant
	}
	ref := got.Ref
	want.Expires = got.Expires
	if anyRef {
		want.Ref = ref
	}
	if got != want {
		return "", ErrGrant
	}
	return ref, nil
}

func grantMAC(key []byte, encoded string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(encoded))
	return hex.EncodeToString(mac.Sum(nil))
}
