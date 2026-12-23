package routepolicy

import "github.com/excalibase/provisioning-poc/internal/authz"

const (
	workflowsPattern = "/api/projects/{projectId}/workflows"
	workflowPattern  = workflowsPattern + "/{workflowId}"
	runsPattern      = "/api/projects/{projectId}/workflow-executions"
	runPattern       = runsPattern + "/{executionId}"
)

// workflowRows cover a project's workflows and their runs (EXC-296): reads on
// the viewer rung, authoring, running and logs on the developer rung.
var workflowRows = []Row{
	{Methods: get, Pattern: workflowsPattern + "/", Auth: AuthSession, Action: authz.WorkflowList, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret},
	{Methods: post, Pattern: workflowsPattern + "/validate", Trust: trustNone, Auth: AuthSession, Action: authz.WorkflowValidate, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Note: "parses only; saves and runs nothing"},
	{Methods: post, Pattern: workflowsPattern + "/", Trust: trustExempt, TrustWhy: whyWorkflowsDark, Auth: AuthSession, Action: authz.WorkflowCreate, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper},
	{Methods: get, Pattern: workflowPattern, Auth: AuthSession, Action: authz.WorkflowGet, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret, Note: "the source names secrets, never their values"},
	{Methods: put, Pattern: workflowPattern, Trust: trustExempt, TrustWhy: whyWorkflowsDark, Auth: AuthSession, Action: authz.WorkflowUpdate, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "saves a new revision"},
	{Methods: del, Pattern: workflowPattern, Trust: trustExempt, TrustWhy: whyWorkflowsDark, Auth: AuthSession, Action: authz.WorkflowDelete, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "ends the runs, then removes the workflow"},
	{Methods: post, Pattern: workflowPattern + "/enable", Trust: trustExempt, TrustWhy: whyWorkflowsDark, Auth: AuthSession, Action: authz.WorkflowUpdate, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper},
	{Methods: post, Pattern: workflowPattern + "/disable", Trust: trustExempt, TrustWhy: whyWorkflowsDark, Auth: AuthSession, Action: authz.WorkflowUpdate, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper},
	{Methods: get, Pattern: workflowPattern + "/revisions", Auth: AuthSession, Action: authz.WorkflowGet, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret},
	{Methods: get, Pattern: workflowPattern + "/revisions/{revision}", Auth: AuthSession, Action: authz.WorkflowGet, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret},
	{Methods: post, Pattern: workflowPattern + "/executions", Trust: trustExempt, TrustWhy: whyWorkflowsDark, Auth: AuthSession, Action: authz.WorkflowRun, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper},
	{Methods: get, Pattern: runsPattern + "/", Auth: AuthSession, Action: authz.WorkflowListRuns, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret},
	{Methods: get, Pattern: runPattern, Auth: AuthSession, Action: authz.WorkflowGetRun, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret, Note: "task states, errors and outputs, with secrets masked; no log tails"},
	{Methods: get, Pattern: runPattern + "/logs", Auth: AuthSession, Action: authz.WorkflowGetRunLogs, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Discloses: NoSecret, Note: "log tails, on the same rung as function logs"},
	{Methods: post, Pattern: runPattern + "/kill", Trust: trustExempt, TrustWhy: whyWorkflowsDark, Auth: AuthSession, Action: authz.WorkflowKillRun, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper},
}
