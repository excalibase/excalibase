package storagesvc

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Links on our own host (EXC-1076). A customer never sees the object store's
// address: every upload, download and public link names the platform's own
// origin and a path built from the project id, the bucket's name and the key.
// The store's account, its platform bucket and the internal bucket id stay on
// our side.
//
// A private link carries two query values: exp (unix seconds) and sig, an
// HMAC-SHA256 over the operation, project, bucket id, key (or upload id) and
// expiry. The bucket id is in the signature but not in the link: the route
// resolves the bucket name to the id it holds now, so a link minted for a
// bucket that was deleted and re-created under the same name no longer
// verifies. The same fields and the same key make the same token anywhere that
// holds the key, which is what lets an edge worker front these links later.

const (
	linkSignDomain = "excalibase-link-sign-v1"
	linkSealDomain = "excalibase-link-seal-v1"
	linkOpDownload = "download"
	linkOpUpload   = "upload"
	linkOpHeld     = "held-backup"
	minLinkKeyLen  = 16

	// LinkSignPath, LinkUploadPath and LinkPublicPath are the route prefixes
	// the links point at, under the platform's /storage/v1.
	LinkSignPath   = "/storage/v1/object/sign/"
	LinkUploadPath = "/storage/v1/object/upload/"
	LinkPublicPath = "/storage/v1/object/public/"
	// LinkHeldBackupPath is the download of a held backup (EXC-1136).
	LinkHeldBackupPath = "/storage/v1/object/held-backup/"
)

// ErrLinkInvalid is every refusal of a link: a bad signature, an expired one, a
// malformed one. One error for all of them, so an answer does not say which.
var ErrLinkInvalid = errors.New("link is not valid")

// LinkSigner mints and checks the links. The zero value is not usable.
type LinkSigner struct {
	origin  string
	signKey []byte
	sealKey []byte
	now     func() time.Time
}

// NewLinkSigner builds a signer for links under origin (scheme://host[:port], no
// path) from a secret of at least 16 bytes shared by every replica.
func NewLinkSigner(origin string, secret []byte) (*LinkSigner, error) {
	parsed, err := url.Parse(origin)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" ||
		(parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.User != nil {
		return nil, fmt.Errorf("link origin %q must be a bare http(s) origin", origin)
	}
	if len(secret) < minLinkKeyLen {
		return nil, fmt.Errorf("link secret must be at least %d bytes", minLinkKeyLen)
	}
	return &LinkSigner{
		origin:  parsed.Scheme + "://" + parsed.Host,
		signKey: derive(secret, linkSignDomain),
		sealKey: derive(secret, linkSealDomain),
		now:     time.Now,
	}, nil
}

func derive(secret []byte, domain string) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(domain))
	return mac.Sum(nil)
}

// field length-prefixes a value so two different field lists never read the same.
func field(b *strings.Builder, value string) {
	b.WriteString(strconv.Itoa(len(value)))
	b.WriteByte(':')
	b.WriteString(value)
}

func (l *LinkSigner) sign(op string, fields ...string) string {
	var canonical strings.Builder
	field(&canonical, op)
	for _, f := range fields {
		field(&canonical, f)
	}
	mac := hmac.New(sha256.New, l.signKey)
	mac.Write([]byte(canonical.String()))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// check compares in constant time and refuses an expired or malformed expiry.
func (l *LinkSigner) check(sig, exp, op string, fields ...string) error {
	expiry, err := strconv.ParseInt(exp, 10, 64)
	if err != nil || !l.now().Before(time.Unix(expiry, 0)) {
		return ErrLinkInvalid
	}
	want := l.sign(op, append(fields, exp)...)
	if !hmac.Equal([]byte(want), []byte(sig)) {
		return ErrLinkInvalid
	}
	return nil
}

func (l *LinkSigner) expiry(ttl time.Duration) (time.Time, string) {
	at := l.now().Add(ttl).Truncate(time.Second)
	return at, strconv.FormatInt(at.Unix(), 10)
}

// DownloadLink is a link that reads one object until the returned time. With
// download set the answer is served as a file, not rendered.
func (l *LinkSigner) DownloadLink(projectID, bucketName, bucketID, key string, download bool, ttl time.Duration) (string, time.Time) {
	at, exp := l.expiry(ttl)
	flag := "0"
	if download {
		flag = "1"
	}
	sig := l.sign(linkOpDownload, projectID, bucketID, key, flag, exp)
	query := url.Values{"exp": {exp}, "sig": {sig}}
	if download {
		query.Set("d", "1")
	}
	return l.origin + LinkSignPath + url.PathEscape(projectID) + "/" + url.PathEscape(bucketName) + "/" + escapeKeyPath(key) + "?" + query.Encode(), at
}

// VerifyDownload checks the query values of a download link against what the
// route resolved from its path: the bucket id the bucket's name holds now.
func (l *LinkSigner) VerifyDownload(projectID, bucketID, key, exp string, download bool, sig string) error {
	flag := "0"
	if download {
		flag = "1"
	}
	return l.check(sig, exp, linkOpDownload, projectID, bucketID, key, flag)
}

// UploadLink is a link that takes exactly one body of this type and length
// into the staged upload uploadID, until the returned time.
func (l *LinkSigner) UploadLink(projectID, bucketName, bucketID, uploadID, mimeType string, size int64, ttl time.Duration) (string, time.Time) {
	at, exp := l.expiry(ttl)
	sig := l.sign(linkOpUpload, projectID, bucketID, uploadID, mimeType, strconv.FormatInt(size, 10), exp)
	query := url.Values{"exp": {exp}, "sig": {sig}, "size": {strconv.FormatInt(size, 10)}, "type": {mimeType}}
	return l.origin + LinkUploadPath + url.PathEscape(projectID) + "/" + url.PathEscape(bucketName) + "/" + url.PathEscape(uploadID) + "?" + query.Encode(), at
}

// VerifyUpload checks an upload link's query values.
func (l *LinkSigner) VerifyUpload(projectID, bucketID, uploadID, mimeType string, size int64, exp, sig string) error {
	return l.check(sig, exp, linkOpUpload, projectID, bucketID, uploadID, mimeType, strconv.FormatInt(size, 10))
}

// PublicLink is the permanent link of an object in a public bucket: no
// signature, the same own-host path.
func (l *LinkSigner) PublicLink(projectID, bucketName, key string) string {
	return l.origin + LinkPublicPath + url.PathEscape(projectID) + "/" + url.PathEscape(bucketName) + "/" + escapeKeyPath(key)
}

// HeldBackupLink is a link that reads an org's held backup until the returned
// time. It names no store: the route finds the object from the record.
func (l *LinkSigner) HeldBackupLink(orgID, backupID string, ttl time.Duration) (string, time.Time) {
	at, exp := l.expiry(ttl)
	query := url.Values{"exp": {exp}, "sig": {l.sign(linkOpHeld, orgID, backupID, exp)}}
	return l.origin + LinkHeldBackupPath + url.PathEscape(orgID) + "/" + url.PathEscape(backupID) + "?" + query.Encode(), at
}

// VerifyHeldBackup checks a held-backup link's query values.
func (l *LinkSigner) VerifyHeldBackup(orgID, backupID, exp, sig string) error {
	return l.check(sig, exp, linkOpHeld, orgID, backupID)
}

// Origin is the platform address every link names.
func (l *LinkSigner) Origin() string { return l.origin }

// SealID turns a store-side upload id into one a client can hold without
// learning the store key: AES-GCM under a key of ours, bound to the aad it is sealed for (the
// project, and for an app caller its bucket and user too), so another one cannot open it and a damaged one does not open at
// all.
func (l *LinkSigner) SealID(aad, id string) string {
	block, _ := aes.NewCipher(l.sealKey)
	gcm, _ := cipher.NewGCM(block)
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(gcm.Seal(nonce, nonce, []byte(id), []byte(aad)))
}

// OpenID reverses SealID.
func (l *LinkSigner) OpenID(aad, sealed string) (string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(sealed)
	if err != nil {
		return "", ErrLinkInvalid
	}
	block, _ := aes.NewCipher(l.sealKey)
	gcm, _ := cipher.NewGCM(block)
	if len(raw) < gcm.NonceSize() {
		return "", ErrLinkInvalid
	}
	plain, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], []byte(aad))
	if err != nil {
		return "", ErrLinkInvalid
	}
	return string(plain), nil
}
