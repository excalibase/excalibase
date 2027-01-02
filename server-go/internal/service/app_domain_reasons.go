package service

import (
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// What a customer reads about a custom domain is one of the sentences here (EXC-1070): the network's and
// the certificate issuer's own errors name the platform's addresses and objects, so they go to our log.

const (
	routeNotWrittenReason = "the route could not be written; verify again"
	certificateOurFault   = apphost.OurFaultReason + "; you need to do nothing"

	certificateRateFailures = "the certificate authority has seen too many failed attempts for this domain; check its DNS record and wait"
	certificateRateIssued   = "the certificate authority allows no more certificates for this domain for now; this can take up to a week"
	certificateRateOther    = "the certificate authority's limit for this domain is reached; we try again later"
	certificateForbidden    = "a CAA record on the domain does not let our certificate authority issue; remove that record"
	certificateNameServers  = "the domain's name servers gave no usable answer (SERVFAIL, timeout or DNSSEC failure); check them with your DNS provider"
	certificateNoDNS        = "the certificate authority found no DNS record for the domain; add the CNAME record shown here"
	certificateUnreachable  = "the certificate authority could not reach the domain over HTTP on port 80; " +
		"check its DNS record and any proxy or firewall in front of it"
	certificateRedirects = "the domain redirects too many times when the certificate authority visits it; remove the redirect loop"
	certificateOther     = "something else answers for the domain; check that its DNS record points only here " +
		"and that no proxy changes /.well-known/acme-challenge/"
	certificateBadTLS = "the domain sends the certificate authority on to HTTPS with a certificate that does not work; " +
		"do not redirect /.well-known/acme-challenge/"
	certificateRejected  = "the certificate authority will not issue for this domain name, so it cannot work; use a different name"
	certificateNotIssued = "the certificate could not be issued; check the domain's DNS record and that nothing in front of it blocks port 80; " +
		"if they are right, " + apphost.OurFaultReason
)

var customerSentences = []string{certificateOurFault, certificateRateFailures, certificateRateIssued, certificateRateOther,
	certificateForbidden, certificateNameServers, certificateNoDNS, certificateUnreachable, certificateRedirects,
	certificateOther, certificateBadTLS, certificateRejected, certificateNotIssued}

var (
	// acmeErrorType reads the error types of RFC 8555 section 6.7 out of a message.
	acmeErrorType = regexp.MustCompile(`urn:ietf:params:acme:error:([A-Za-z]+)`)
	// The rate limit sentences of the authority: some limits are on the platform's account, not the domain.
	ourAccountLimit = regexp.MustCompile(`new orders|new registrations|override request|from this account|from this IP`)
	issuedLimit     = regexp.MustCompile(`certificates .*already issued`)
	retryAfter      = regexp.MustCompile(`retry after (\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}) UTC`)
	answeredWrong   = regexp.MustCompile(`(?i)invalid response|did not match|incorrect`)
	// ourSide is a failure between the platform and the authority, or inside the platform.
	ourSide = regexp.MustCompile(`context deadline exceeded|non-ACME API error|Failed to (create|retrieve|finalize|fetch)|not routed yet|(?i:issuer|timeout|timed out|quota|webhook)`)
)

// certificateSentence reads the authority's error type first; words decide only where there is none.
func certificateSentence(raw string) string {
	var types []string
	for _, match := range acmeErrorType.FindAllStringSubmatch(raw, -1) {
		types = append(types, match[1])
	}
	if slices.Contains(types, "rejectedIdentifier") || slices.Contains(types, "unsupportedIdentifier") {
		return certificateRejected
	}
	for _, kind := range types {
		if kind != "compound" {
			return sentenceForType(kind, raw)
		}
	}
	return sentenceForWords(raw)
}

func sentenceForType(kind, raw string) string {
	switch kind {
	case "rateLimited":
		return rateLimitSentence(raw)
	case "caa":
		return certificateForbidden
	case "dns":
		// Only a name that resolves to nothing is a missing record; a timeout or a failed validation is the name servers'.
		if strings.Contains(raw, "NXDOMAIN") || strings.Contains(raw, "no valid IP addresses") {
			return certificateNoDNS
		}
		return certificateNameServers
	case "connection":
		if strings.Contains(strings.ToLower(raw), "too many redirects") {
			return certificateRedirects
		}
		return certificateUnreachable
	case "incorrectResponse":
		return certificateOther
	case "unauthorized":
		// The same type refuses the platform's own account, which names no response of the domain.
		if answeredWrong.MatchString(raw) {
			return certificateOther
		}
	case "tls":
		return certificateBadTLS
	}
	return certificateOurFault
}

func rateLimitSentence(raw string) string {
	sentence := certificateRateOther
	switch {
	case ourAccountLimit.MatchString(raw):
		return certificateOurFault
	case strings.Contains(raw, "failed authorizations"):
		sentence = certificateRateFailures
	case issuedLimit.MatchString(raw):
		sentence = certificateRateIssued
	}
	if at := retryAfter.FindStringSubmatch(raw); at != nil {
		sentence += " (possible again after " + at[1] + " UTC)"
	}
	return sentence
}

// sentenceForWords reads a message without an error type: cert-manager's own check of the address, its
// failures towards the authority, and the single host's edge.
func sentenceForWords(raw string) string {
	switch {
	case strings.HasPrefix(raw, "the edge serves no valid certificate"):
		if strings.Contains(raw, "dial ") {
			return certificateOurFault
		}
	case strings.Contains(raw, "self check") && strings.Contains(raw, "no such host"):
		return certificateNoDNS
	case strings.Contains(raw, "wrong status code"), strings.Contains(raw, "did not get expected response"):
		return certificateOther
	case strings.Contains(raw, "self check"):
		return certificateUnreachable
	case ourSide.MatchString(raw):
		return certificateOurFault
	}
	return certificateNotIssued
}

// logCause writes the raw cause to our log once for each change of it: a domain is followed on every pass
// and an app's hostname is asked about on every poll.
func (s *AppDomainService) logCause(subject, raw string) {
	if previous, _ := s.loggedCauses.Swap(subject, raw); previous != raw {
		log.Printf("certificate of %q: %q", subject, raw)
	}
}

func lookupFailedReason(host string) string {
	return fmt.Sprintf("the CNAME of %s could not be looked up; we will try again", host)
}

func lookupDetachedReason(host string) string {
	return fmt.Sprintf("the CNAME of %s could not be looked up for too long, so the domain was disconnected; verify it again", host)
}

func addressInUseReason(target string) string {
	return fmt.Sprintf("another app of this project was renamed and still answers at %s; deploy that app, then verify this domain again", target)
}

// ourReasons matches every reason this service writes, so a text stored by an older version is known.
var ourReasons = func() *regexp.Regexp {
	const name = `[^ :]+`
	quoted := make([]string, len(customerSentences))
	for i, sentence := range customerSentences {
		quoted[i] = regexp.QuoteMeta(sentence)
	}
	sentences := `(?:` + strings.Join(quoted, "|") + `)(?: \(possible again after [0-9 :-]+ UTC\))?`
	named := func(text string) string { return strings.ReplaceAll(regexp.QuoteMeta(text), "HOST", name) }
	return regexp.MustCompile(`^(?:` + strings.Join([]string{
		name + ` has no CNAME; add one pointing at ` + name,
		name + ` has a CNAME to ` + name + `, not ` + name,
		`the CNAME of ` + name + ` points at "[^" ]*", not ` + name,
		named(addressInUseReason("HOST")),
		named(lookupFailedReason("HOST")),
		named(lookupDetachedReason("HOST")),
		regexp.QuoteMeta(routeNotWrittenReason),
		sentences,
		strings.ReplaceAll(named(attemptFailedReason("HOST", "CAUSE")), "CAUSE", sentences),
		named(notIssuedReason("HOST")) + `(?:; its CNAME must point at ` + name + `)?`,
	}, "|") + `)$`)
}()

// detachedCNAME is the reason of a domain taken off for what its CNAME named.
var detachedCNAME = regexp.MustCompile(`^the CNAME of [^ :]+ points at "[^" ]*", not [^ :]+$`)

const detachedNext = ". The domain was disconnected. If its record names an address this app has or had, for example " +
	"before a rename, click Verify: the record can stay as it is. Otherwise change the record first, then click Verify"

// shownReason is a stored reason as the customer reads it. target is empty while it cannot be read.
func shownReason(stored, status, target string) string {
	if status == apphost.DomainDetached && detachedCNAME.MatchString(stored) {
		return stored + detachedNext
	}
	if target == "" {
		target = "the app's own address"
	}
	if stored == "" || ourReasons.MatchString(stored) {
		return stored
	}
	if status == apphost.DomainDetached {
		return "the domain is no longer connected; make sure its DNS record points at " + target + ", then verify it again"
	}
	return "the domain could not be checked; make sure its DNS record points at " + target + ". We keep trying"
}
