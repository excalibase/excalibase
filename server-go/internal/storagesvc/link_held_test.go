package storagesvc

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

func heldQuery(t *testing.T, link string) (string, url.Values) {
	t.Helper()
	parsed, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.Scheme + "://" + parsed.Host + parsed.EscapedPath(), parsed.Query()
}

func TestHeldBackupLinkIsOnOurHostAndVerifiesOnlyWhatItWasMintedFor(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	signer := testSigner(t, now)
	link, expires := signer.HeldBackupLink("org-1", "hb-1", 5*time.Minute)
	address, q := heldQuery(t, link)
	if address != "https://api.example.test/storage/v1/object/held-backup/org-1/hb-1" || !expires.Equal(now.Add(5*time.Minute)) {
		t.Fatalf("link %s expiring %v", link, expires)
	}
	exp, sig := q.Get("exp"), q.Get("sig")
	if err := signer.VerifyHeldBackup("org-1", "hb-1", exp, sig); err != nil {
		t.Fatalf("a fresh link must verify: %v", err)
	}
	flipped := "A" + sig[1:]
	if strings.HasPrefix(sig, "A") {
		flipped = "B" + sig[1:]
	}
	for name, err := range map[string]error{
		"other org":    signer.VerifyHeldBackup("org-2", "hb-1", exp, sig),
		"other backup": signer.VerifyHeldBackup("org-1", "hb-2", exp, sig),
		"flipped sig":  signer.VerifyHeldBackup("org-1", "hb-1", exp, flipped),
		"later expiry": signer.VerifyHeldBackup("org-1", "hb-1", "1900000000", sig),
		"empty sig":    signer.VerifyHeldBackup("org-1", "hb-1", exp, ""),
	} {
		if err == nil {
			t.Errorf("%s: a tampered link verified", name)
		}
	}
	signer.now = func() time.Time { return now.Add(5 * time.Minute) }
	if err := signer.VerifyHeldBackup("org-1", "hb-1", exp, sig); err == nil {
		t.Error("an expired link verified")
	}
}

// A file link and a held-backup link are signed for different operations: neither opens the other.
func TestAFileTokenNeverOpensAHeldBackupNorTheReverse(t *testing.T) {
	signer := testSigner(t, time.Unix(1_800_000_000, 0))
	_, file := heldQuery(t, first(signer.DownloadLink("org-1", "hb-1", "hb-1", "", false, time.Minute)))
	if err := signer.VerifyHeldBackup("org-1", "hb-1", file.Get("exp"), file.Get("sig")); err == nil {
		t.Error("a file download token opened a held backup")
	}
	_, held := heldQuery(t, first(signer.HeldBackupLink("org-1", "hb-1", time.Minute)))
	if err := signer.VerifyDownload("org-1", "hb-1", "", held.Get("exp"), false, held.Get("sig")); err == nil {
		t.Error("a held-backup token opened a file")
	}
}

func first(link string, _ time.Time) string { return link }
