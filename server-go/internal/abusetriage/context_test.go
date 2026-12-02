package abusetriage

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

var contextNow = time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

func sampleFacts() Facts {
	created := contextNow.Add(-72 * time.Hour)
	return Facts{
		ReviewID: 7, Signal: "relay_symmetry", Status: "open", Tier: "free", Peak: 61.5,
		FirstSeen: contextNow.Add(-2 * time.Hour), LastSeen: contextNow,
		Evidence: map[string]float64{"ratio": 1.01},
		OwnerID:  "usr-secret-id", OwnerEmail: "canary.local@gmail.com", OwnerCreatedAt: &created,
		ProjectName: "shop", AppID: "app-secret-id", AppName: "web",
		App: &AppFacts{Image: "ghcr.io/acme/vless:1.0", Ports: []int{8080, 9000}, EnvNames: []string{"UUID", "PORT"}},
	}
}

func TestBuildContext_CarriesTheMetadataTheAgentNeeds(t *testing.T) {
	view := BuildContext(sampleFacts(), contextNow, testOwnerKey)
	if !view.Resolved || view.ReviewID != 7 || view.Signal != "relay_symmetry" || view.Tier != "free" {
		t.Fatalf("review numbers: %+v", view)
	}
	if view.AccountAgeDays != 3 || view.EmailDomain != "gmail.com" {
		t.Fatalf("account facts: age=%d domain=%q", view.AccountAgeDays, view.EmailDomain)
	}
	if view.App == nil || view.App.Image != "ghcr.io/acme/vless:1.0" || len(view.App.EnvNames) != 2 || len(view.App.Ports) != 2 {
		t.Fatalf("app facts: %+v", view.App)
	}
	if len(view.Untrusted) == 0 {
		t.Fatal("customer-authored fields must be listed as untrusted")
	}
}

func TestBuildContext_NeverCarriesAnIdentifierOrAnAddress(t *testing.T) {
	facts := sampleFacts()
	body, err := json.Marshal(BuildContext(facts, contextNow, testOwnerKey))
	if err != nil {
		t.Fatal(err)
	}
	for _, canary := range []string{"usr-secret-id", "app-secret-id", "canary.local", "canary"} {
		if strings.Contains(string(body), canary) {
			t.Fatalf("%q leaked into the context: %s", canary, body)
		}
	}
}

func TestBuildContext_ACustomEmailDomainIsOnlyCalledCustom(t *testing.T) {
	facts := sampleFacts()
	facts.OwnerEmail = "founder@acme-private.example"
	view := BuildContext(facts, contextNow, testOwnerKey)
	body, _ := json.Marshal(view)
	if view.EmailDomain != "custom" || strings.Contains(string(body), "acme-private") {
		t.Fatalf("a company domain names a person: %s", body)
	}
}

func TestBuildContext_APublicDomainIsMatchedWithoutCaseOrTrailingNoise(t *testing.T) {
	facts := sampleFacts()
	facts.OwnerEmail = "X@Outlook.COM"
	if got := BuildContext(facts, contextNow, testOwnerKey).EmailDomain; got != "outlook.com" {
		t.Fatalf("got %q", got)
	}
	facts.OwnerEmail = "not-an-address"
	if got := BuildContext(facts, contextNow, testOwnerKey).EmailDomain; got != "custom" {
		t.Fatalf("an unparsable address is custom, got %q", got)
	}
}

var testOwnerKey = bytes.Repeat([]byte("k"), MinOwnerKeyLen)

func TestBuildContext_OwnerRefDependsOnTheServerKey(t *testing.T) {
	otherKey := bytes.Repeat([]byte("z"), MinOwnerKeyLen)
	if BuildContext(sampleFacts(), contextNow, testOwnerKey).OwnerRef == BuildContext(sampleFacts(), contextNow, otherKey).OwnerRef {
		t.Fatal("the same id must give a different reference under a different key")
	}
}

func TestBuildContext_OwnerRefIsAnHMACOfTheID(t *testing.T) {
	mac := hmac.New(sha256.New, testOwnerKey)
	mac.Write([]byte(sampleFacts().OwnerID))
	want := hex.EncodeToString(mac.Sum(nil))[:ownerRefLen]
	if got := BuildContext(sampleFacts(), contextNow, testOwnerKey).OwnerRef; got != want {
		t.Fatalf("ref %q, want the HMAC-SHA256 %q", got, want)
	}
}

func TestNewHandler_RefusesAMissingOrShortKey(t *testing.T) {
	for _, key := range []string{"", "short"} {
		if handler, err := NewHandler(&fakeStore{}, Config{OwnerRefKey: []byte(key)}); err == nil || handler != nil {
			t.Fatalf("key %q must be refused, got %v", key, err)
		}
	}
}

func TestBuildContext_OwnerRefIsStableAndNotTheID(t *testing.T) {
	first, second := BuildContext(sampleFacts(), contextNow, testOwnerKey), BuildContext(sampleFacts(), contextNow, testOwnerKey)
	other := sampleFacts()
	other.OwnerID = "usr-other"
	if first.OwnerRef != second.OwnerRef || first.OwnerRef == BuildContext(other, contextNow, testOwnerKey).OwnerRef {
		t.Fatal("the reference must be stable per owner and differ between owners")
	}
	if first.OwnerRef == "usr-secret-id" || len(first.OwnerRef) != 16 {
		t.Fatalf("ref %q", first.OwnerRef)
	}
}

func TestBuildContext_TextFromTheCustomerIsCapped(t *testing.T) {
	facts := sampleFacts()
	facts.AppName = strings.Repeat("n", 500)
	facts.ProjectName = strings.Repeat("p", 500)
	facts.App.Image = strings.Repeat("i", 900)
	for i := 0; i < 300; i++ {
		facts.App.EnvNames = append(facts.App.EnvNames, "NAME")
	}
	view := BuildContext(facts, contextNow, testOwnerKey)
	if len(view.AppName) > maxNameLen || len(view.ProjectName) > maxNameLen || len(view.App.Image) > maxImageLen || len(view.App.EnvNames) > maxEnvNames {
		t.Fatalf("caps ignored: %d %d %d %d", len(view.AppName), len(view.ProjectName), len(view.App.Image), len(view.App.EnvNames))
	}
}

func TestBuildContext_ARegistryCredentialInTheImageStringIsDropped(t *testing.T) {
	facts := sampleFacts()
	facts.App.Image = "deploy:hunter2@registry.example.com/acme/app:1"
	body, _ := json.Marshal(BuildContext(facts, contextNow, testOwnerKey))
	if strings.Contains(string(body), "hunter2") || strings.Contains(string(body), "deploy:") {
		t.Fatalf("credential leaked: %s", body)
	}
}

func TestBuildContext_ADigestSeparatorIsNotACredential(t *testing.T) {
	facts := sampleFacts()
	facts.App.Image = "ghcr.io/acme/app@sha256:abcd"
	if got := BuildContext(facts, contextNow, testOwnerKey).App.Image; got != facts.App.Image {
		t.Fatalf("a digest reference must survive, got %q", got)
	}
}

func TestBuildContext_AMissingAppOrOwnerIsUnresolvedNeverGuessed(t *testing.T) {
	gone := sampleFacts()
	gone.App = nil
	view := BuildContext(gone, contextNow, testOwnerKey)
	if view.Resolved || view.Reason == "" || view.App != nil || view.Signal != "relay_symmetry" {
		t.Fatalf("a finding about an app that is gone: %+v", view)
	}
	noOwner := sampleFacts()
	noOwner.OwnerCreatedAt = nil
	if view := BuildContext(noOwner, contextNow, testOwnerKey); view.Resolved || view.EmailDomain != "" {
		t.Fatalf("an owner that is gone: %+v", view)
	}
}

func TestBuildContext_AnOwnerLevelFindingNeedsNoApp(t *testing.T) {
	facts := sampleFacts()
	facts.AppID, facts.AppName, facts.App = "", "", nil
	if view := BuildContext(facts, contextNow, testOwnerKey); !view.Resolved || view.App != nil {
		t.Fatalf("owner-level: %+v", view)
	}
}
