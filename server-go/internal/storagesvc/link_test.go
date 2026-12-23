package storagesvc

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

func testSigner(t *testing.T, now time.Time) *LinkSigner {
	t.Helper()
	signer, err := NewLinkSigner("https://api.example.test", []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	signer.now = func() time.Time { return now }
	return signer
}

func TestLinkSignerRefusesWeakInput(t *testing.T) {
	for name, tc := range map[string]struct {
		origin string
		key    []byte
	}{
		"no origin":    {"", []byte("0123456789abcdef0123456789abcdef")},
		"path origin":  {"https://api.example.test/storage", []byte("0123456789abcdef0123456789abcdef")},
		"short key":    {"https://api.example.test", []byte("short")},
		"ftp origin":   {"ftp://api.example.test", []byte("0123456789abcdef0123456789abcdef")},
		"query origin": {"https://api.example.test?x=1", []byte("0123456789abcdef0123456789abcdef")},
	} {
		if _, err := NewLinkSigner(tc.origin, tc.key); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestDownloadLinkShapeAndVerify(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	signer := testSigner(t, now)
	link, expires := signer.DownloadLink("proj1", "media", "bkt_secretid", "a b/c#d.png", true, 5*time.Minute)
	if !expires.Equal(now.Add(5 * time.Minute)) {
		t.Fatalf("expiry %v", expires)
	}
	parsed, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Scheme+"://"+parsed.Host != "https://api.example.test" {
		t.Fatalf("link is not on our own host: %s", link)
	}
	if !strings.HasPrefix(parsed.EscapedPath(), "/storage/v1/object/sign/proj1/media/a%20b/c%23d.png") {
		t.Fatalf("path %s", parsed.EscapedPath())
	}
	if strings.Contains(link, "bkt_") {
		t.Fatalf("link names the internal bucket id: %s", link)
	}
	q := parsed.Query()
	if err := signer.VerifyDownload("proj1", "bkt_secretid", "a b/c#d.png", q.Get("exp"), q.Get("d") == "1", q.Get("sig")); err != nil {
		t.Fatalf("a fresh link must verify: %v", err)
	}
}

func TestDownloadLinkRejectsEveryTamper(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	signer := testSigner(t, now)
	link, _ := signer.DownloadLink("proj1", "media", "bkt_one", "k.png", false, time.Minute)
	parsed, _ := url.Parse(link)
	q := parsed.Query()
	exp, sig := q.Get("exp"), q.Get("sig")
	cases := map[string]error{
		"other project": signer.VerifyDownload("proj2", "bkt_one", "k.png", exp, false, sig),
		"other bucket":  signer.VerifyDownload("proj1", "bkt_two", "k.png", exp, false, sig),
		"other key":     signer.VerifyDownload("proj1", "bkt_one", "j.png", exp, false, sig),
		"download flag": signer.VerifyDownload("proj1", "bkt_one", "k.png", exp, true, sig),
		"later expiry":  signer.VerifyDownload("proj1", "bkt_one", "k.png", "1900000000", false, sig),
		"empty sig":     signer.VerifyDownload("proj1", "bkt_one", "k.png", exp, false, ""),
		"junk sig":      signer.VerifyDownload("proj1", "bkt_one", "k.png", exp, false, "!!!"),
		"junk expiry":   signer.VerifyDownload("proj1", "bkt_one", "k.png", "soon", false, sig),
	}
	for name, err := range cases {
		if err == nil {
			t.Errorf("%s: a tampered link verified", name)
		}
	}
}

func TestDownloadLinkExpires(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	signer := testSigner(t, now)
	link, _ := signer.DownloadLink("proj1", "media", "bkt_one", "k.png", false, time.Minute)
	parsed, _ := url.Parse(link)
	q := parsed.Query()
	signer.now = func() time.Time { return now.Add(61 * time.Second) }
	if err := signer.VerifyDownload("proj1", "bkt_one", "k.png", q.Get("exp"), false, q.Get("sig")); err == nil {
		t.Fatal("an expired link verified")
	}
	signer.now = func() time.Time { return now.Add(59 * time.Second) }
	if err := signer.VerifyDownload("proj1", "bkt_one", "k.png", q.Get("exp"), false, q.Get("sig")); err != nil {
		t.Fatalf("a live link was refused: %v", err)
	}
}

func TestDownloadAndUploadSignaturesAreNotInterchangeable(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	signer := testSigner(t, now)
	link, _ := signer.UploadLink("proj1", "media", "bkt_one", "upl_abc", "image/png", 10, time.Minute)
	parsed, _ := url.Parse(link)
	q := parsed.Query()
	if err := signer.VerifyDownload("proj1", "bkt_one", "upl_abc", q.Get("exp"), false, q.Get("sig")); err == nil {
		t.Fatal("an upload signature opened a download")
	}
	if err := signer.VerifyUpload("proj1", "bkt_one", "upl_abc", "image/png", 10, q.Get("exp"), q.Get("sig")); err != nil {
		t.Fatalf("upload link must verify: %v", err)
	}
	for name, err := range map[string]error{
		"other size": signer.VerifyUpload("proj1", "bkt_one", "upl_abc", "image/png", 11, q.Get("exp"), q.Get("sig")),
		"other type": signer.VerifyUpload("proj1", "bkt_one", "upl_abc", "text/html", 10, q.Get("exp"), q.Get("sig")),
		"other id":   signer.VerifyUpload("proj1", "bkt_one", "upl_xyz", "image/png", 10, q.Get("exp"), q.Get("sig")),
	} {
		if err == nil {
			t.Errorf("%s: a tampered upload link verified", name)
		}
	}
}

func TestPublicLinkIsOnOurHostWithoutInternalNames(t *testing.T) {
	signer := testSigner(t, time.Unix(1_800_000_000, 0))
	link := signer.PublicLink("proj1", "media", "dir/x y.png")
	want := "https://api.example.test/storage/v1/object/public/proj1/media/dir/x%20y.png"
	if link != want {
		t.Fatalf("got %s want %s", link, want)
	}
}

func TestSealedIDHidesAndBindsTheProject(t *testing.T) {
	signer := testSigner(t, time.Unix(1_800_000_000, 0))
	raw := "projects/proj1/buckets/bkt_one/.staging/upl_1+multipartid"
	sealed := signer.SealID("proj1", raw)
	if strings.Contains(sealed, "bkt_") || strings.Contains(sealed, "projects") || strings.Contains(sealed, "+") {
		t.Fatalf("sealed id shows the store key: %s", sealed)
	}
	got, err := signer.OpenID("proj1", sealed)
	if err != nil || got != raw {
		t.Fatalf("open: %q %v", got, err)
	}
	if _, err := signer.OpenID("proj2", sealed); err == nil {
		t.Fatal("another project opened the id")
	}
	if _, err := signer.OpenID("proj1", sealed[:20]+flip(sealed[20])+sealed[21:]); err == nil {
		t.Fatal("a damaged id opened")
	}
	if _, err := signer.OpenID("proj1", raw); err == nil {
		t.Fatal("a raw store key was accepted as an id")
	}
}

// parsedLink is a customer link taken apart the way a route receives it.
type parsedLink struct {
	path  []string
	last  string
	query url.Values
}

func parseLink(t *testing.T, link string) parsedLink {
	t.Helper()
	parsed, err := url.Parse(link)
	if err != nil {
		t.Fatalf("parse link: %v", err)
	}
	segments := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	return parsedLink{path: segments, last: segments[len(segments)-1], query: parsed.Query()}
}

// newLinkedService is NewService with a test signer installed, as the wiring
// does in production.
func newLinkedService(store BucketStore, r2 *R2Client, quotas map[string]int64) *Service {
	svc := NewService(store, r2, quotas)
	signer, _ := NewLinkSigner("https://api.example.test", []byte("0123456789abcdef0123456789abcdef"))
	svc.SetLinkSigner(signer)
	return svc
}

// flip returns a different character of the base64url alphabet.
func flip(c byte) string {
	if c == 'A' {
		return "B"
	}
	return "A"
}
