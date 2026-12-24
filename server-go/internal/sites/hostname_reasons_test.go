package sites

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/cfworkers"
)

// The messages are those of the provider's page of custom hostname error codes, and the certificate
// authority's as it relays them.
func TestProviderMessagesBecomeOurSentences(t *testing.T) {
	cases := []struct{ raw, want string }{
		{"Zone does not have a fallback origin set.", apphost.OurFaultReason},
		{"Fallback origin is in a status of `initializing`, `pending_deployment`, `pending_deletion`, or `deleted`.", apphost.OurFaultReason},
		{"Custom hostname does not `CNAME` to this zone.", "does not point at us yet"},
		{"None of the `A` or `AAAA` records are owned by this account and the pre-generated ownership validation token was not found.", "does not point at us yet"},
		{"This account and the pre-generated ownership validation token was not found.", "does not point at us yet"},
		{"SERVFAIL looking up CAA for www.example.com - the domain's nameservers may be malfunctioning", "name servers"},
		{"CAA record for www.example.com prevents issuance", "CAA record"},
		{"caa_error: the CA is not allowed", "CAA record"},
		{"DNS problem: query timed out looking up A for www.example.com", "name servers"},
		{"DNS problem: NXDOMAIN looking up CAA for www.example.com", "no DNS record"},
		{"something new about ssl_zone_setting 7f3a", "not confirmed yet"},
	}
	for _, tc := range cases {
		got := hostnameErrors(cfworkers.CustomHostname{VerificationErrors: []string{tc.raw}})
		if len(got) != 1 || !strings.Contains(got[0], tc.want) {
			t.Errorf("%q reads %q, want %q", tc.raw, got, tc.want)
			continue
		}
		for _, internal := range []string{"zone", "fallback", "account", "CDN", "7f3a"} {
			if strings.Contains(got[0], internal) {
				t.Errorf("%q shows %q", got[0], internal)
			}
		}
	}
}

func TestHostnameErrorsSayEachThingOnce(t *testing.T) {
	got := hostnameErrors(cfworkers.CustomHostname{
		VerificationErrors: []string{"Custom hostname does not `CNAME` to this zone.", "This account and the pre-generated ownership validation token was not found."},
		SSL:                cfworkers.HostnameSSL{ValidationErrors: []cfworkers.ValidationError{{Message: "CAA record prevents issuance"}, {Message: ""}}},
	})
	if len(got) != 2 {
		t.Fatalf("errors = %q", got)
	}
}

func TestOnlyARefusalOfTheNameIsTheCustomers(t *testing.T) {
	cases := []struct {
		refusal cfworkers.APIError
		want    bool
	}{
		{cfworkers.APIError{Status: 403, Message: "Authentication error"}, false},
		{cfworkers.APIError{Status: 403, Message: "hostname not allowed"}, false},
		{cfworkers.APIError{Status: 429, Message: "not allowed, slow down"}, false},
		{cfworkers.APIError{Status: 500, Message: "hostname not allowed"}, false},
		{cfworkers.APIError{Status: 400, Message: "You have exceeded the custom hostname quota for this zone."}, false},
		{cfworkers.APIError{Status: 400, Message: "invalid ssl setting 7f3a"}, false},
		{cfworkers.APIError{Status: 400, Message: "custom hostnames are not permitted on your plan"}, false},
		{cfworkers.APIError{Status: 400, Message: "hostname not allowed"}, true},
	}
	for _, tc := range cases {
		if got := refusesTheName(&tc.refusal); got != tc.want {
			t.Errorf("%d %q: refusesTheName = %v, want %v", tc.refusal.Status, tc.refusal.Message, got, tc.want)
		}
	}
}

// Rows written before hold the provider's words; they are mapped when read, and our own texts are kept.
func TestStoredHostnameErrorsAreMappedWhenRead(t *testing.T) {
	ours := []string{
		"add the TXT record _excalibase-challenge.www.example.com with the value excalibase-verify=abc to prove the domain is yours; nothing is set up until it is seen",
		"the TXT record _excalibase-challenge.www.example.com could not be looked up yet; it is tried again",
		"the TXT record _excalibase-challenge.www.example.com is gone; add it back to serve the domain again",
		"this domain was taken off at 2026-12-24T01:00:00Z; it is proven again from 2026-12-24T02:00:00Z",
		"the CDN could not be asked about this domain; it is checked again in a few minutes",
		"the CDN stopped serving this domain (moved, certificate active); it is proven and added again on the next check; " + reasonNotPointed + "; " + reasonCAA,
		ErrHostnameTaken.Error(), ErrCustomDomainsFull.Error(), reasonNotPointed, reasonNameRefused, reasonNotConfirmed,
	}
	for _, text := range ours {
		if got := shownErrors([]string{text}); len(got) != 1 || got[0] != text {
			t.Errorf("our own text %q reads %q", text, got)
		}
	}
	old := []string{
		"the CDN refused this domain: Authentication error",
		"Zone does not have a fallback origin set.",
		"the CDN stopped serving this domain (moved, certificate active); it is proven and added again on the next check; Zone does not have a fallback origin set.",
	}
	for _, text := range old {
		got := strings.Join(shownErrors([]string{text}), " ")
		for _, internal := range []string{"Authentication", "one does not", "fallback"} {
			if strings.Contains(got, internal) {
				t.Errorf("%q reads %q", text, got)
			}
		}
	}
}
