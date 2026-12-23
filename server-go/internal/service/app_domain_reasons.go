package service

import (
	"fmt"
	"regexp"
	"strings"
)

// What a customer reads about a custom domain is one of the sentences here (EXC-1070): the network's and
// the certificate issuer's own errors name the platform's addresses and objects, so they go to our log.

const (
	routeNotWrittenReason = "the route could not be written; verify again"

	certificateRateLimited = "the certificate authority has had too many requests for this domain; wait an hour"
	certificateForbidden   = "a CAA record on the domain does not let our certificate authority issue; remove that record"
	certificateNoDNS       = "the certificate authority could not look the domain up; check its DNS record"
	certificateUnreachable = "the certificate authority could not reach the domain over HTTP on port 80; " +
		"check its DNS record and any proxy or firewall in front of it"
	certificateNotIssued = "the certificate could not be issued; check the domain's DNS record and that nothing in front of it blocks port 80"
)

// certificateCauses are read in this order: a rate limit or a CAA refusal may also mention the DNS or a
// connection, and a name that does not resolve is also a failed connection.
var certificateCauses = []struct {
	marks    *regexp.Regexp
	sentence string
}{
	// The single host's own edge failing is ours, not the customer's domain.
	{regexp.MustCompile(`^the edge serves no valid certificate`), certificateNotIssued},
	{regexp.MustCompile(`(?i)rate ?limit|too many`), certificateRateLimited},
	{regexp.MustCompile(`\bCAA\b|:caa\b`), certificateForbidden},
	{regexp.MustCompile(`(?i)no such host|nxdomain|dns problem|:dns\b|no valid (a|aaaa|ip) `), certificateNoDNS},
	{regexp.MustCompile(`(?i)connection (refused|reset)|timeout|timed out|unreachable|:connection\b|:unauthorized\b|invalid response|wrong status code|self check`), certificateUnreachable},
}

func certificateSentence(raw string) string {
	for _, cause := range certificateCauses {
		if cause.marks.MatchString(raw) {
			return cause.sentence
		}
	}
	return certificateNotIssued
}

func lookupFailedReason(host string) string {
	return fmt.Sprintf("the CNAME of %s could not be looked up; we will try again", host)
}

// ourReasons matches every reason this service writes, so a text stored by an older version is known.
var ourReasons = func() *regexp.Regexp {
	const name = `[^ :]+`
	sentences := strings.Join([]string{quoted(certificateRateLimited), quoted(certificateForbidden), quoted(certificateNoDNS),
		quoted(certificateUnreachable), quoted(certificateNotIssued)}, "|")
	notIssued := strings.ReplaceAll(quoted(notIssuedReason("HOST")), "HOST", name)
	return regexp.MustCompile(`^(?:` + strings.Join([]string{
		name + ` has no CNAME; add one pointing at ` + name,
		name + ` has a CNAME to ` + name + `, not ` + name,
		`the CNAME of ` + name + ` points at "[^" ]*", not ` + name,
		strings.ReplaceAll(quoted(lookupFailedReason("HOST")), "HOST", name),
		quoted(routeNotWrittenReason),
		sentences,
		strings.ReplaceAll(strings.ReplaceAll(quoted(attemptFailedReason("HOST", "CAUSE")), "HOST", name), "CAUSE", `(?:`+sentences+`)`),
		notIssued + `(?:; its CNAME must point at ` + name + `)?`,
	}, "|") + `)$`)
}()

func quoted(text string) string { return regexp.QuoteMeta(text) }

// shownReason is a stored reason as the customer reads it.
func shownReason(stored, target string) string {
	if stored == "" || ourReasons.MatchString(stored) {
		return stored
	}
	return "the domain could not be checked; make sure its DNS record points at " + target + ". We keep trying"
}
