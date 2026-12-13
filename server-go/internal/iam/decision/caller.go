package decision

import "strings"

// Caller is what the credential in front of the router says about itself.
type Caller struct {
	UserID    string
	Anonymous bool
	// PlatformAdmin is whether the caller holds the platform permission a row
	// names; the same flag stands for "holds every platform permission".
	PlatformAdmin bool
	// ReadOnly is a token whose scopes permit no mutating method.
	ReadOnly bool
	// NonSession is a credential that is not a signed-in Studio session.
	NonSession bool
	// Restricted is any narrowed token: scope-limited or bound to a project.
	Restricted bool
	// BoundProjectID is the project the token is bound to, or "".
	BoundProjectID string
	// BoundContainerID is the project container BoundProjectID belongs to, read from the
	// database by whoever builds the Caller. A route that reads a project through its org
	// accepts any spelling of the project's id, so the binding is compared by container;
	// a binding that could not be resolved is "" and reaches no project there.
	BoundContainerID string
	// BoundSiteID is the site a deploy token was minted for.
	BoundSiteID     string
	Capabilities    []string
	SiteDeployToken bool
	MetricsKey      bool
	// KeyPolicyOrgID is the org of the policy an access key carries, "" for any other credential. Such a key works
	// in that org only, and only where its own policy (Input.KeyGrants) allows too.
	KeyPolicyOrgID string
}

func (c Caller) hasKeyPolicy() bool { return c.KeyPolicyOrgID != "" }

// bootstrapCapabilityPrefix is held by the platform-bootstrap token alone.
const bootstrapCapabilityPrefix = "service-tokens:manage:"

func (c Caller) isCapabilityToken() bool { return len(c.Capabilities) > 0 }

func (c Caller) holdsBootstrapCapability() bool {
	for _, capability := range c.Capabilities {
		if strings.HasPrefix(capability, bootstrapCapabilityPrefix) {
			return true
		}
	}
	return false
}
