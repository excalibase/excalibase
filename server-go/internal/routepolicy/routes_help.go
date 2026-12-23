package routepolicy

import "github.com/excalibase/provisioning-poc/internal/authz"

// helpRows is Studio's help assistant (EXC-1190).
var helpRows = []Row{
	{Methods: post, Pattern: "/api/help/ask", Action: authz.SelfAskHelp, Trust: trustNone, Auth: AuthSession, SessionOnly: true, Owner: OwnerNone, Unrestricted: true, Note: "a question for the help assistant: answered from the published docs only, nothing about a project or account is sent to the model, and the question is not stored or logged; limited per user per day and by a monthly money cap; mounted only where the operator set its key (EXC-1190)"},
}
