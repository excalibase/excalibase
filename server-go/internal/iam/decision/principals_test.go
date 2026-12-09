package decision

import (
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

const (
	testOrg       = "org-a"
	testProject   = "prj-aaaaaaaaaaaa"
	otherProject  = "prj-zzzzzzzzzzzz"
	testSite      = "site-1"
	bootstrapCapa = "service-tokens:manage:svc-auth"
)

var orgRoles = []string{"", domain.OrgRoleViewer, domain.OrgRoleDeveloper, domain.OrgRoleAdmin, domain.OrgRoleOwner}

// everyPrincipal is each combination of the facts the matrix drives a route
// with, minus the combinations no credential can have: a capability token is
// a platform principal and nothing else, an anonymous caller holds nothing, a
// platform admin is no member of a customer's org (EXC-757), and every limit
// on a credential narrows it.
func everyPrincipal() []routepolicy.Principal {
	out := []routepolicy.Principal{{Name: "anonymous", Anonymous: true}}
	for _, capabilities := range [][]string{{bootstrapCapa}, {"vault:read"}} {
		out = append(out, routepolicy.Principal{Name: "capability " + capabilities[0], PlatformAdmin: true, Capabilities: capabilities})
	}
	for _, role := range orgRoles {
		for bits := 0; bits < 1<<8; bits++ {
			if p, ok := fromBits(role, bits); ok {
				out = append(out, p)
			}
		}
	}
	return out
}

func fromBits(role string, bits int) (routepolicy.Principal, bool) {
	flag := func(position int) bool { return bits&(1<<position) != 0 }
	p := routepolicy.Principal{
		OrgRole: role, PlatformAdmin: flag(0), ReadOnly: flag(1), NonSession: flag(2), Restricted: flag(3),
		ForeignProject: flag(4), BoundSameProject: flag(5), SiteDeployToken: flag(6), MetricsKey: flag(7),
	}
	narrowed := p.ReadOnly || p.IsBound() || p.SiteDeployToken || p.MetricsKey
	impossible := (p.PlatformAdmin && role != "") ||
		(narrowed && !p.Restricted) ||
		(p.NonSession && p.Restricted) ||
		(p.ForeignProject && p.BoundSameProject) ||
		(p.SiteDeployToken && (p.MetricsKey || p.PlatformAdmin)) ||
		(p.MetricsKey && p.PlatformAdmin)
	p.Name = nameOf(p)
	return p, !impossible
}

func nameOf(p routepolicy.Principal) string {
	var parts []string
	add := func(on bool, name string) {
		if on {
			parts = append(parts, name)
		}
	}
	add(p.OrgRole != "", "role="+p.OrgRole)
	add(p.PlatformAdmin, "platformAdmin")
	add(p.ReadOnly, "readOnly")
	add(p.NonSession, "nonSession")
	add(p.Restricted, "restricted")
	add(p.ForeignProject, "foreignProject")
	add(p.BoundSameProject, "boundSameProject")
	add(p.SiteDeployToken, "siteDeployToken")
	add(p.MetricsKey, "metricsKey")
	return strings.Join(append([]string{"principal"}, parts...), " ")
}

// callerOf is the credential facts of a synthetic principal.
func callerOf(p routepolicy.Principal) Caller {
	caller := Caller{
		UserID: "usr-1", Anonymous: p.Anonymous, PlatformAdmin: p.PlatformAdmin, ReadOnly: p.ReadOnly,
		NonSession: p.NonSession, Restricted: p.Restricted, Capabilities: p.Capabilities,
		SiteDeployToken: p.SiteDeployToken, MetricsKey: p.MetricsKey,
	}
	if p.SiteDeployToken {
		caller.BoundSiteID = testSite
	}
	switch {
	case p.ForeignProject:
		caller.BoundProjectID, caller.BoundContainerID = otherProject, otherProject
	case p.BoundSameProject || p.SiteDeployToken || p.MetricsKey:
		caller.BoundProjectID, caller.BoundContainerID = testProject, testProject
	}
	return caller
}

// grantsOf is the managed policy the principal's role stands for, attached org-wide.
func grantsOf(role string) []iam.Grant {
	policy, found := iam.ManagedForRole(role)
	if !found {
		return nil
	}
	return []iam.Grant{{Policy: policy, Scope: iam.ScopeAll}}
}

// roleReaches is the role ladder: orgRoles is ordered lowest first, and a
// non-member (the empty role) reaches nothing.
func roleReaches(role, minRole string) bool {
	position := func(name string) int {
		for i, candidate := range orgRoles {
			if candidate == name {
				return i
			}
		}
		return len(orgRoles)
	}
	return role != "" && position(role) >= position(minRole)
}
