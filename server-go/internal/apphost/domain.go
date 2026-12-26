package apphost

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
	"k8s.io/apimachinery/pkg/util/validation"
)

// A custom domain moves pending -> issuing once its CNAME is seen pointing at
// the app's own hostname, then active once its certificate is issued.
// Issuing, active and issue_failed are routed and hold the hostname against
// every other app; pending and detached hold nothing.
const (
	DomainPending     = "pending"
	DomainIssuing     = "issuing"
	DomainActive      = "active"
	DomainIssueFailed = "issue_failed"
	DomainDetached    = "detached"
)

const (
	MaxDomainsPerApp = 5
	// DomainRecheckInterval is how often a routed domain's CNAME is checked again.
	DomainRecheckInterval = 24 * time.Hour
	// DomainDetachAfter consecutive failed re-checks take the domain's route away.
	DomainDetachAfter = 3
)

var (
	ErrInvalidDomain = errors.New("invalid custom domain")
	// ErrDomainLimit refuses a domain past what the app may hold; see NewDomainLimitError.
	ErrDomainLimit  = NewDomainLimitError(MaxDomainsPerApp)
	ErrDomainExists = errors.New("the app already has this domain")
	// ErrDomainClaimed refuses a domain another app has already verified.
	ErrDomainClaimed  = errors.New("another app already serves this domain")
	ErrDomainNotFound = errors.New("domain not found")
)

// DomainLimitError is ErrDomainLimit with the number the app is held to, which is the plan's when a plan sets one.
type DomainLimitError struct{ Max int }

// NewDomainLimitError says an app may hold at most limit custom domains.
func NewDomainLimitError(limit int) *DomainLimitError { return &DomainLimitError{Max: limit} }

func (e *DomainLimitError) Error() string {
	if e.Max < MaxDomainsPerApp {
		return fmt.Sprintf("your plan allows at most %d custom domains per app; remove one, or move to a higher plan", e.Max)
	}
	return fmt.Sprintf("an app may have at most %d custom domains", e.Max)
}

// Is makes every limit refusal answer errors.Is(err, ErrDomainLimit), so each caller maps them alike.
func (e *DomainLimitError) Is(target error) bool {
	_, ok := target.(*DomainLimitError)
	return ok
}

// OurFaultReason is what a customer reads about a domain that fails through no fault of theirs.
const OurFaultReason = "the fault is on our side"

type Domain struct {
	ID                  string     `json:"id"`
	ProjectID           string     `json:"projectId"`
	AppID               string     `json:"appId"`
	Hostname            string     `json:"hostname"`
	Status              string     `json:"status"`
	FailureReason       string     `json:"failureReason,omitempty"`
	ConsecutiveFailures int        `json:"consecutiveFailures"`
	VerifiedAt          *time.Time `json:"verifiedAt,omitempty"`
	LastCheckedAt       *time.Time `json:"lastCheckedAt,omitempty"`
	CreatedAt           time.Time  `json:"createdAt"`
}

// DomainRoutable reports whether the platform routes the domain to the app.
func DomainRoutable(status string) bool {
	return status == DomainIssuing || status == DomainActive || status == DomainIssueFailed
}

// NormalizeCustomDomain refuses what cannot be proven with a CNAME: an apex
// (a CNAME cannot sit there), a public suffix, a wildcard, an address, and
// anything under the platform's own app domain.
func NormalizeCustomDomain(raw, platformDomain string) (string, error) {
	host, err := hostFromInput(raw)
	if err != nil {
		return "", err
	}
	if problems := validation.IsDNS1123Subdomain(host); len(problems) > 0 || host == "" {
		return "", fmt.Errorf("%w: %q is not a host name", ErrInvalidDomain, raw)
	}
	for _, label := range strings.Split(host, ".") {
		if len(validation.IsDNS1123Label(label)) > 0 {
			return "", fmt.Errorf("%w: %q is not a host name", ErrInvalidDomain, raw)
		}
	}
	if net.ParseIP(host) != nil {
		return "", fmt.Errorf("%w: an address is not a domain", ErrInvalidDomain)
	}
	registered, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil || registered == host {
		if !strings.Contains(host, ".") {
			return "", fmt.Errorf("%w: %q is not a full domain name; give a host name such as www.example.com", ErrInvalidDomain, host)
		}
		// Never suggest a name that would be refused in turn.
		if platformErr := CheckPlatformHost(host, []string{platformDomain}); platformErr != nil {
			return "", platformErr
		}
		return "", fmt.Errorf("%w: %q is a registered domain or a public suffix; use a subdomain such as www.%s", ErrInvalidDomain, host, host)
	}
	platform := strings.ToLower(platformDomain)
	if platform != "" && (host == platform || strings.HasSuffix(host, "."+platform)) {
		return "", fmt.Errorf("%w: %q is under the platform's own domain", ErrInvalidDomain, host)
	}
	return host, nil
}

// brandLabel is the registered-domain label no customer domain may carry: every excalibase.* domain is ours.
const brandLabel = "excalibase"

// CheckPlatformHost refuses a host that is one of the platform's own: any host under a reserved domain, and any
// domain whose registered name is excalibase.*. The answer names no host (EXC-1098); host is already normalised.
func CheckPlatformHost(host string, reserved []string) error {
	refused := fmt.Errorf("%w: this is a platform address", ErrInvalidDomain)
	if registered, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
		if label, _, _ := strings.Cut(registered, "."); label == brandLabel {
			return refused
		}
	}
	for _, domain := range reserved {
		domain = strings.ToLower(strings.TrimSpace(domain))
		if domain != "" && (host == domain || strings.HasSuffix(host, "."+domain)) {
			return refused
		}
	}
	return nil
}

// hostFromInput takes the host out of what people paste — a bare host or an
// http(s) URL with a path — and writes an internationalised name in its ASCII
// form, the one DNS and certificates carry.
func hostFromInput(raw string) (string, error) {
	host := strings.TrimSpace(raw)
	if scheme, rest, found := strings.Cut(host, "://"); found {
		if scheme = strings.ToLower(scheme); scheme != "http" && scheme != "https" {
			return "", fmt.Errorf("%w: give the host name only, such as www.example.com", ErrInvalidDomain)
		}
		host = rest
	}
	if end := strings.IndexAny(host, "/?#"); end >= 0 {
		host = host[:end]
	}
	host = strings.TrimSuffix(host, ".")
	if strings.Contains(host, "*") {
		return "", fmt.Errorf("%w: wildcard domains are not supported; add each subdomain, such as www.example.com, on its own", ErrInvalidDomain)
	}
	if strings.ContainsAny(host, "@:") {
		return "", fmt.Errorf("%w: give the host name only, without a user or port, such as www.example.com", ErrInvalidDomain)
	}
	ascii, err := idna.Lookup.ToASCII(host)
	if err != nil {
		return "", fmt.Errorf("%w: %q is not a host name", ErrInvalidDomain, raw)
	}
	return strings.ToLower(ascii), nil
}

// DomainStore persists custom domains, always scoped by project and app.
type DomainStore interface {
	// Add refuses a domain once the app holds limit of them (0 means MaxDomainsPerApp) and a hostname the app
	// already has. An app already over the limit keeps what it has.
	Add(domain *Domain, limit int) error
	List(projectID, appID string) ([]*Domain, error)
	Get(projectID, appID, id string) (*Domain, error)
	// ListRoutable returns the routed domains of every app, for the re-check sweep.
	ListRoutable() ([]*Domain, error)
	// Verify marks the domain issuing, refused with ErrDomainClaimed while another app routes the hostname.
	Verify(projectID, appID, id string, at time.Time) error
	// SetStatus records an observed status; failures counts consecutive failed re-checks.
	SetStatus(id, status, failureReason string, failures int, checkedAt time.Time) error
	Delete(projectID, appID, id string) error
}
