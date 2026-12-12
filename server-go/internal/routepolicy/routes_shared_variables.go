package routepolicy

import "github.com/excalibase/provisioning-poc/internal/authz"

const sharedVariablesPattern = "/api/projects/{projectId}/shared-variables/"

// sharedVariableRows are a project's shared variables (EXC-868): values several of its apps take by
// writing ${{ shared.NAME }} in a variable. A value is as sensitive as a secret app variable, so
// the project's Viewer sees names only and a Developer or above reads and writes values. Nothing is
// injected into an app that does not name the variable.
var sharedVariableRows = []Row{
	{Methods: get, Pattern: sharedVariablesPattern, Auth: AuthSession, Action: authz.ProjectGetSharedVariables, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret, Note: "names for every member; a value only for a caller holding project:ReadSharedVariableValues on a token that can write, checked in the handler; the app routes work the same way"},
	{Methods: put, Pattern: sharedVariablesPattern + "{name}", Trust: trustExempt, TrustWhy: "stores a value only; nothing runs until an app that names it deploys", Auth: AuthSession, Action: authz.ProjectUpdateSharedVariables, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "creates or replaces one variable; the value is never returned by the write; audited by name"},
	{Methods: del, Pattern: sharedVariablesPattern + "{name}", Trust: trustExempt, TrustWhy: "removes a stored value only", Auth: AuthSession, Action: authz.ProjectUpdateSharedVariables, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "a deploy of an app that still names it then fails with the name said; audited by name"},
}
