package routepolicy

import "github.com/excalibase/provisioning-poc/internal/authz"

const appBuildPath = "/api/projects/{projectId}/apps/{appId}/"

// appBuildRows cover git builds of apps (EXC-547), on the same rungs as a site's.
// Every row but the disconnect answers 404 while the appgitbuilds flag is off.
var appBuildRows = []Row{
	{Methods: get, Pattern: appBuildPath + "git", Auth: AuthSession, Action: authz.AppGetGit, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret, Note: "the connected repository and how its image is built; below developer, build arguments are named without their values"},
	{Methods: put, Pattern: appBuildPath + "git", Trust: trustExempt, TrustWhy: whyGitSourceOnly, Auth: AuthSession, Action: authz.AppManageGit, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "the caller's own GitHub sign-in must show the repository; the service refuses a caller below the rung before anything is saved"},
	{Methods: del, Pattern: appBuildPath + "git", Trust: trustExempt, TrustWhy: whyGitSourceOnly, Auth: AuthSession, Action: authz.AppManageGit, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "answers with the flag off, site git builds off or single-host too, so a connection can always be removed"},
	{Methods: post, Pattern: appBuildPath + "git/sign-in", Trust: trustExempt, TrustWhy: whyGitSourceOnly, Auth: AuthSession, Action: authz.AppManageGit, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "binds a single-use state to the caller, project and app"},
	{Methods: get, Pattern: appBuildPath + "git/repositories", Auth: AuthSession, Action: authz.AppManageGit, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Discloses: NoSecret, Note: "only what the caller's own sign-in showed them"},
	{Methods: get, Pattern: appBuildPath + "builds", Auth: AuthSession, Action: authz.AppListBuilds, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret, Note: "below developer, build arguments are named without their values"},
	{Methods: post, Pattern: appBuildPath + "builds", Trust: trustResolves, TrustWhy: "builds an image that is then rolled out as a deploy", Auth: AuthSession, Action: authz.AppBuild, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "counts toward the plan's app builds per hour"},
	{Methods: get, Pattern: appBuildPath + "builds/{buildId}", Auth: AuthSession, Action: authz.AppGetBuild, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Discloses: Secret, Note: "the build log, developers only; build-visible secret values are redacted"},
	// Previews (EXC-660): 404 while the apppreviews feature is off. A preview starts a container only when a pull request opens, through the trust-gated deploy.
	{Methods: get, Pattern: appBuildPath + "previews", Auth: AuthSession, Action: authz.AppListPreviews, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret, Note: "the preview mode and opt-ins of the app's repository, its previews with their unguessable links, and the plan's use; a secret's value is never returned and a plain variable's value only to a Developer or above on a token that can write"},
	{Methods: put, Pattern: appBuildPath + "previews/mode", Trust: trustResolves, TrustWhy: whyPreviewSetting, Auth: AuthSession, Action: authz.AppManagePreviews, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "stores a setting; nothing runs until a pull request opens"},
	{Methods: put, Pattern: appBuildPath + "previews/access", Trust: trustResolves, TrustWhy: whyPreviewSetting, Auth: AuthSession, Action: authz.AppSetPreviewAccess, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "build-visible secrets, API access and public links widen what a preview reaches; audited; forks are refused for apps"},
	{Methods: put, Pattern: appBuildPath + "previews/variables", Trust: trustResolves, TrustWhy: whyPreviewSetting, Auth: AuthSession, Action: authz.AppSetPreviewVariables, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "the variables previews run with: the only way a preview gets any; a secret's value is write-only and never returned or audited; audited by name"},
	{Methods: del, Pattern: appBuildPath + "previews/{previewId}", Trust: trustExempt, TrustWhy: whyRemovesPreview, Auth: AuthSession, Action: authz.AppManagePreviews, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "unroutes and deletes the preview's container; a later push makes it again"},
}
