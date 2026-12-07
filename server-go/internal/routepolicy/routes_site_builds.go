package routepolicy

import "github.com/excalibase/provisioning-poc/internal/authz"

const siteBuildPath = "/api/projects/{projectId}/sites/{siteId}/"

// siteBuildRows cover git builds of sites (EXC-354). Reads on the viewer rung,
// changes and anything touching a sign-in or secret names on the developer rung.
// Every row answers 404 while SITES_GIT_BUILDS_ENABLED is off.
var siteBuildRows = []Row{
	{Methods: get, Pattern: "/api/projects/{projectId}/sites/build-secrets", Auth: AuthSession, Action: authz.SiteListSecrets, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Discloses: NoSecret, Note: "secret names and whether builds see them; values never leave the vault"},
	{Methods: put, Pattern: "/api/projects/{projectId}/sites/build-secrets", Trust: trustExempt, TrustWhy: whySitesExemptInV1, Auth: AuthSession, Action: authz.SiteSetSecrets, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "a build-visible secret ends up in the built files; Studio warns"},
	{Methods: get, Pattern: siteBuildPath + "git", Auth: AuthSession, Action: authz.SiteGetGit, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret, Note: "the connected repository and build settings; build variables are declared non-secret"},
	{Methods: put, Pattern: siteBuildPath + "git", Trust: trustExempt, TrustWhy: whySitesExemptInV1, Auth: AuthSession, Action: authz.SiteManageGit, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "the caller's own GitHub sign-in must show the repository"},
	{Methods: del, Pattern: siteBuildPath + "git", Trust: trustExempt, TrustWhy: whySitesExemptInV1, Auth: AuthSession, Action: authz.SiteManageGit, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper},
	{Methods: post, Pattern: siteBuildPath + "git/sign-in", Trust: trustExempt, TrustWhy: whySitesExemptInV1, Auth: AuthSession, Action: authz.SiteManageGit, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "binds a single-use state to the caller, project and site"},
	{Methods: get, Pattern: siteBuildPath + "git/repositories", Auth: AuthSession, Action: authz.SiteManageGit, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Discloses: NoSecret, Note: "only what the caller's own sign-in showed them"},
	{Methods: get, Pattern: siteBuildPath + "builds", Auth: AuthSession, Action: authz.SiteListBuilds, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret},
	{Methods: post, Pattern: siteBuildPath + "builds", Trust: trustExempt, TrustWhy: whySitesExemptInV1, Auth: AuthSession, Action: authz.SiteBuild, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "counts toward the project's deploys per hour"},
	{Methods: get, Pattern: siteBuildPath + "builds/{buildId}", Auth: AuthSession, Action: authz.SiteGetBuild, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Discloses: Secret, Note: "the build log, developers only: build output can print what a viewer should not see; build-visible secret values are redacted"},
	// Previews (EXC-660): 404 while the sitepreviews feature is off; the opt-ins that reach past a preview are Admin's.
	{Methods: get, Pattern: siteBuildPath + "previews", Auth: AuthSession, Action: authz.SiteListPreviews, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret, Note: "preview hostnames are unguessable links, shown to members only"},
	{Methods: put, Pattern: siteBuildPath + "previews/mode", Trust: trustExempt, TrustWhy: whySitesExemptInV1, Auth: AuthSession, Action: authz.SiteManagePreviews, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "off removes the site's previews"},
	{Methods: put, Pattern: siteBuildPath + "previews/access", Trust: trustExempt, TrustWhy: whySitesExemptInV1, Auth: AuthSession, Action: authz.SiteSetPreviewAccess, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "forks, secrets, API access and public links widen what a preview reaches; audited"},
	{Methods: del, Pattern: siteBuildPath + "previews/{previewId}", Trust: trustExempt, TrustWhy: whySitesExemptInV1, Auth: AuthSession, Action: authz.SiteManagePreviews, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "unroutes, then deletes the preview's Worker"},
	{Methods: post, Pattern: "/api/sites/github/webhook", Trust: trustExempt, TrustWhy: whySitesExemptInV1, Auth: AuthPublic, Note: "X-Hub-Signature-256 over the raw body is the credential; 5 MiB cap before it is checked"},
	{Methods: get, Pattern: "/api/sites/github/callback", Auth: AuthPublic, Discloses: NoSecret, Note: "the single-use, hashed, ten-minute state is the credential"},
}
