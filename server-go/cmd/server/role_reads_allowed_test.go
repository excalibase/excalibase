package main

// roleReadsAllowed is every function that still reads an org role directly,
// keyed by package and function, with why. Anything else asks for a named
// action so a policy can answer it. A function is pinned whole, so adding a
// read to an allowed function needs no new entry: review its diff.
const (
	whyGate         = "mounts a route gate at the rung its route-table row states"
	whyLadder       = "the role ladder itself"
	whyRoleName     = "defines or validates a role name, answers no check"
	whyStore        = "stores or reads the role column, answers no check"
	whyProjectRoles = "project roles, another ladder than the org roles"
	whyDBRole       = "compares a database login role, not an org role"
	whyTable        = "the route table's own role, until policies answer"
)

var roleReadsAllowed = map[string]string{
	"cmd/server:mountAuthHooks":            whyGate,
	"cmd/server:mountAuthProviders":        whyGate,
	"cmd/server:mountBackfills":            whyGate,
	"cmd/server:mountContainerProjects":    whyGate,
	"cmd/server:mountDBReadAddress":        whyGate,
	"cmd/server:mountInternalRegistry":     whyGate,
	"cmd/server:mountLogDrains":            whyGate,
	"cmd/server:mountMetricsEndpoint":      whyGate,
	"cmd/server:mountSSHTunnelSwitch":      whyGate,
	"cmd/server:mountProjectScopedRoutes":  whyGate,
	"cmd/server:mountProvisioningRoutes":   whyGate,
	"cmd/server:mountSchemaRoutes":         whyGate,
	"cmd/server:mountVaultAndSchemaRoutes": whyGate,

	"internal/auth:OrgRoleAtLeast":             whyLadder,
	"internal/auth:orgRoleRank":                whyLadder,
	"internal/domain:const OrgRoleOwner":       "declares the role names",
	"internal/domain:const OrgRoleAdmin":       "declares the role names",
	"internal/domain:const OrgRoleDeveloper":   "declares the role names",
	"internal/domain:const OrgRoleViewer":      "declares the role names",
	"internal/auth:var projectRolePermissions": whyProjectRoles,

	"internal/handler:AIActivityHandler.mayRevokeMembersToken": "compares two members: only an owner revokes an owner's or admin's token",
	"internal/handler:OrgHandler.UpdateOrgMemberRole":          whyRoleName,
	"internal/handler:rightsOf":                                "reports canDelete and canAdminister to Studio from the role until the policies decide",
	"internal/handler:isValidOrgRole":                          whyRoleName,

	"internal/iam/membership:orgsReached":    "copies an org to show the role of the person's managed policy in place of the stored one; no decision reads it",
	"internal/iam/membership:ofStanding":     "the role shown for a person the policies decide is their managed policy's, for display only",
	"internal/iam/membership:GrantsOf":       "the one place a membership row's role becomes grants",
	"internal/iam/membership:Grants.AtLeast": "the one place a stored role is compared by rank",
	"internal/iam/membership:Grants.Holds":   "the one place a stored role answers for an action",
	"internal/iam/membership:Grants.IsOwner": "the one place a stored role is compared to owner",
	"internal/iam:var managedIDs":            "names the managed policy of each role",
	"internal/iam:managedDocument":           "derives each managed policy from the route table's rungs",

	"internal/middleware:ProjectAccess.May":         "answers an action through the role until policies do",
	"internal/middleware:ProjectAccess.MemberRole":  "gives the rights endpoint the stored role it still reports",
	"internal/middleware:ProjectAccess.RoleAtLeast": whyLadder,
	"internal/middleware:holdsRung":                 "the route gate holds the row's role; while the policies decide it passes what the enforcing gate allowed",

	"internal/routepolicy:const roleOwner":                            whyTable,
	"internal/routepolicy:const roleAdmin":                            whyTable,
	"internal/routepolicy:const roleDeveloper":                        whyTable,
	"internal/routepolicy:const roleViewer":                           whyTable,
	"internal/routepolicy:type Principal":                             whyTable,
	"internal/handler:isValidProjectRole":                             whyProjectRoles,
	"internal/service:ProvisioningService.authenticatesByCertificate": whyDBRole,
	"internal/service:ProvisioningService.fileMySQLLogins":            whyDBRole,
	"internal/service:ProvisioningService.rotateTargets":              whyDBRole,
	"internal/service:ProvisioningService.syncOwnerSecret":            whyDBRole,
	"internal/service:rotatedPassword":                                whyDBRole,
	"internal/routepolicy:RoleHolds":                                  "the one place a role answers for an action",
	"internal/routepolicy:expectTenant":                               whyTable,
	"internal/routepolicy:platformAdminOutsider":                      whyTable,

	"internal/service:mayOpenSSHTunnel": "the one place the SSH authorizer meets the action check",
	// IAM: goes when the tunnel authorizer asks the policies instead of the role.
	"internal/sshtunnel:PostgresFacts.MemberRole": "hands the key user's stored role to mayOpenSSHTunnel, which asks it for the tunnel action",

	"internal/storage/postgres:var audienceRoles":          "the roles a credit notice is mailed to",
	"internal/storage/postgres:GrantOrgOwnerInTx":          whyStore,
	"internal/storage/postgres:Store.AddOrgMember":         whyStore,
	"internal/storage/postgres:Store.FindOrgsByUser":       whyStore,
	"internal/storage/postgres:Store.GetOrgMember":         whyStore,
	"internal/storage/postgres:Store.ListOrgMembers":       whyStore,
	"internal/iam:var ownerOnlyActions":                    "finds the actions only the top rung holds, from the route table's rungs",
	"internal/storage/postgres:actorState.isOwner":         "an owner-level change is for an owner row, read under the locks of the change",
	"internal/storage/postgres:reachesOwner":               "whether what a person holds hands them owner-level power",
	"internal/storage/postgres:lockOwnersAndMember":        "locks every owner row with the member's, so a change cannot orphan the org",
	"internal/storage/postgres:ownersIn":                   "counts the owners a change would leave, to keep an org's last one",
	"internal/storage/postgres:refuseChange":               "the owner rules of a write to attachments: last owner, accountable owner, who may act on an owner",
	"internal/storage/postgres:var orgRoles":               "the roles the member table accepts, to refuse a role it does not know",
	"internal/storage/postgres:insertOwnedOrg":             whyStore,
	"internal/storage:MemberChangeRefusal":                 "keeps an org's last owner, and lets only an owner change an owner, under the store's lock",
	"internal/storage:ownerCount":                          "keeps an org's last owner",
	"internal/testutil/fakestore:Orgs.FindOrgsByUser":      whyStore,
	"internal/testutil/fakestore:Orgs.UpdateOrgMemberRole": whyStore,
	"internal/testutil/fakestore:Orgs.roles":               whyStore,
	"internal/testutil/fakestore:Orgs.recordOwned":         whyStore,
}
