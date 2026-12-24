package sites

import (
	"errors"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/cfworkers"
)

// What the CDN and the certificate authority say about a custom domain names the platform's own setup, so
// the customer reads one of these sentences and the message goes to our log (EXC-1070).
const (
	reasonNotPointed   = "the domain does not point at us yet; add the DNS records listed below"
	reasonNameServers  = "the domain's name servers gave no usable answer (SERVFAIL, timeout or DNSSEC failure); check them with your DNS provider"
	reasonCAA          = "a CAA record on the domain does not let our certificate authority issue; remove that record"
	reasonNoDNS        = "the certificate authority found no DNS record for the domain; add the records listed below"
	reasonNameRefused  = "this domain name cannot be used here; use a different name"
	notAskedReason     = "the CDN could not be asked about this domain; it is checked again in a few minutes"
	reasonNotConfirmed = "the domain is not confirmed yet; check the DNS records listed below. If they are right, " + apphost.OurFaultReason
)

var providerCauses = []struct {
	marks    *regexp.Regexp
	sentence string
}{
	{regexp.MustCompile(`(?i)fallback origin|quota`), apphost.OurFaultReason},
	{regexp.MustCompile(`SERVFAIL|DNSSEC|DNS problem: .*timed out`), reasonNameServers},
	{regexp.MustCompile(`NXDOMAIN`), reasonNoDNS},
	{regexp.MustCompile(`\bCAA\b|(?i:caa_error)`), reasonCAA},
	{regexp.MustCompile("(?i)CNAME|`?AAAA`? records|ownership"), reasonNotPointed},
}

func providerSentence(raw string) string {
	for _, cause := range providerCauses {
		if cause.marks.MatchString(raw) {
			return cause.sentence
		}
	}
	return reasonNotConfirmed
}

// providerMessages are what the CDN and the certificate authority last said was wrong.
func providerMessages(answer cfworkers.CustomHostname) []string {
	messages := slices.Clone(answer.VerificationErrors)
	for _, failure := range answer.SSL.ValidationErrors {
		messages = append(messages, failure.Message)
	}
	return slices.DeleteFunc(messages, func(message string) bool { return message == "" })
}

// hostnameErrors are those messages as the customer reads them, each thing once.
func hostnameErrors(answer cfworkers.CustomHostname) []string {
	out := []string{}
	for _, message := range providerMessages(answer) {
		if sentence := providerSentence(message); !slices.Contains(out, sentence) {
			out = append(out, sentence)
		}
	}
	return out
}

// NoteProvider writes a provider's raw words to our log once for each change of them: a domain is checked
// again and again.
func (s *Service) NoteProvider(hostname, raw string) {
	if previous, _ := s.loggedProvider.Swap(hostname, raw); previous != raw && raw != "" {
		log.Printf("custom domain %q: %q", hostname, raw)
	}
}

// ourHostnameTexts matches every text this package writes, so a row holding a provider's words is known.
var ourHostnameTexts = func() *regexp.Regexp {
	sentences := []string{}
	for _, text := range []string{reasonNotPointed, reasonNameServers, reasonCAA, reasonNoDNS, reasonNameRefused,
		reasonNotConfirmed, apphost.OurFaultReason} {
		sentences = append(sentences, regexp.QuoteMeta(text))
	}
	said := `(?:` + strings.Join(sentences, "|") + `)`
	return regexp.MustCompile(`^(?:` + strings.Join([]string{
		said,
		`add the TXT record \S+ with the value \S+ to prove the domain is yours; nothing is set up until it is seen`,
		`the TXT record \S+ could not be looked up yet; it is tried again`,
		`the TXT record \S+ is gone; add it back to serve the domain again`,
		`this domain was taken off at \S+; it is proven again from \S+`,
		regexp.QuoteMeta(notAskedReason),
		`the CDN stopped serving this domain \([a-z_]*, certificate [a-z_]*\); it is proven and added again on the next check(?:; ` + said + `)*`,
		regexp.QuoteMeta(ErrHostnameTaken.Error()),
		regexp.QuoteMeta(ErrCustomDomainsFull.Error()),
	}, "|") + `)$`)
}()

// shownErrors are a row's errors as the customer reads them: a row written before may hold provider words.
func shownErrors(stored []string) []string {
	out := []string{}
	for _, text := range stored {
		if !ourHostnameTexts.MatchString(text) {
			text = providerSentence(text)
		}
		if !slices.Contains(out, text) {
			out = append(out, text)
		}
	}
	return out
}

func shown(hostname *CustomHostname) *CustomHostname {
	if hostname == nil {
		return nil
	}
	read := *hostname
	read.Errors = shownErrors(hostname.Errors)
	return &read
}

var (
	nameNotAllowed = regexp.MustCompile(`(?i)not allowed|prohibited|banned|high risk|reserved|not permitted`)
	// ourAccount marks a "not allowed" that is about our plan or account rather than the name.
	ourAccount = regexp.MustCompile(`(?i)\b(plan|account|quota|token|subscription|entitle\w*)\b`)
)

// refusesTheName is the CDN refusing this domain name, the only refusal the customer can fix. Our own
// token, plan, quota or setup being refused, a rate limit or an outage says nothing about the domain:
// its proof stays and a later check tries again.
func refusesTheName(err error) bool {
	var refusal *cfworkers.APIError
	if !errors.As(err, &refusal) || refusal.Status < 400 || refusal.Status >= 500 {
		return false
	}
	switch refusal.Status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests:
		return false
	}
	return !cfworkers.IsDuplicateCustomHostname(err) && nameNotAllowed.MatchString(refusal.Message) &&
		!ourAccount.MatchString(refusal.Message)
}
