package routepolicy

import "github.com/excalibase/provisioning-poc/internal/authz"

const (
	iamPoliciesRoute = "/api/orgs/{orgId}/iam/policies/"
	iamPolicyRoute   = iamPoliciesRoute + "{policyId}"
	iamHeldRoute     = "/api/orgs/{orgId}/iam/members/{userId}/policies/"
	noteIAMOff       = "unmounted while FEATURE_IAM is off (EXC-980)"
)

// iamRows are the routes that manage an org's policies and who holds them (EXC-980). Every one sits on the admin
// rung, and a write refuses a narrowed token. The store judges the caller again inside the change: a caller may not
// hand out more than they hold, and only an Owner touches owner-level power.
var iamRows = []Row{
	{Methods: get, Pattern: iamPoliciesRoute, Auth: AuthSession, Action: authz.IAMListPolicies, Param: ParamOrg, Owner: OwnerOrgMembership, MinRole: roleAdmin, Discloses: NoSecret, Note: "the built-in policies and the org's own; " + noteIAMOff},
	{Methods: post, Pattern: iamPoliciesRoute, Trust: trustNone, Auth: AuthSession, Action: authz.IAMWritePolicy, Param: ParamOrg, Owner: OwnerOrgMembership, Unrestricted: true, MinRole: roleAdmin, Note: "a policy that names more than the caller holds is refused; a project and a database are resolved and written by prj- id and internal key, and a foreign or unknown one is refused alike; an app, site, function or bucket is named by name, never looked up, so a name freed by a delete means whatever takes it next; " + noteIAMOff},
	{Methods: get, Pattern: iamPolicyRoute, Auth: AuthSession, Action: authz.IAMListPolicies, Param: ParamOrg, Owner: OwnerOrgMembership, MinRole: roleAdmin, Discloses: NoSecret, Note: "one policy, built-in or the org's own; " + noteIAMOff},
	{Methods: put, Pattern: iamPolicyRoute, Trust: trustNone, Auth: AuthSession, Action: authz.IAMWritePolicy, Param: ParamOrg, Owner: OwnerOrgMembership, Unrestricted: true, MinRole: roleAdmin, Note: "the next version of the org's own policy; built-in policies are read-only; an edit may not widen the caller's own access; " + noteIAMOff},
	{Methods: del, Pattern: iamPolicyRoute, Trust: trustNone, Auth: AuthSession, Action: authz.IAMWritePolicy, Param: ParamOrg, Owner: OwnerOrgMembership, Unrestricted: true, MinRole: roleAdmin, Note: "refused with 409 while anyone holds the policy; " + noteIAMOff},
	{Methods: get, Pattern: iamPolicyRoute + "/holders", Auth: AuthSession, Action: authz.IAMListPolicies, Param: ParamOrg, Owner: OwnerOrgMembership, MinRole: roleAdmin, Discloses: NoSecret, Note: "who holds the policy, and where; " + noteIAMOff},
	{Methods: get, Pattern: iamHeldRoute, Auth: AuthSession, Action: authz.IAMListPolicies, Param: ParamOrg, Owner: OwnerOrgMembership, MinRole: roleAdmin, Discloses: NoSecret, Note: "what one member holds; a person who is not a member is a 404; " + noteIAMOff},
	{Methods: post, Pattern: iamHeldRoute, Trust: trustNone, Auth: AuthSession, Action: authz.IAMUpdateMember, Param: ParamOrg, Owner: OwnerOrgMembership, Unrestricted: true, MinRole: roleAdmin, Note: "attaches a policy to a member, never to someone who has not accepted an invite; the caller must hold all it gives, and owner-level power is for an Owner; " + noteIAMOff},
	{Methods: del, Pattern: iamHeldRoute + "{policyId}", Trust: trustNone, Auth: AuthSession, Action: authz.IAMUpdateMember, Param: ParamOrg, Owner: OwnerOrgMembership, Unrestricted: true, MinRole: roleAdmin, Note: "detaches a policy at the scope in the query; a caller cannot detach a deny from themselves; " + noteIAMOff},
}
