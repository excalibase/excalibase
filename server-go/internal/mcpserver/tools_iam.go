package mcpserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/excalibase/provisioning-poc/internal/features"
)

// Policies and service accounts of an organisation (EXC-980), behind iam. Every tool is one call into the IAM
// routes, which judge the caller: what a policy may name, what a person may give, and what only an Owner may touch.
// Every change asks twice, whatever the confirmation setting says: the first call changes nothing and says what
// would change, and the second, with the token, makes the change. A key's secret is in the answer that creates it
// and in nothing else: the audit entry of a call never holds its arguments or its answer.

const (
	iamAPI      = "/api/orgs/"
	segPolicies = "policies"
	segAccounts = "service-accounts"
	segKeys     = "keys"
	verbEnable  = "enable"
	keyDeleted  = "deleted"
	keyRevoked  = "revoked"
)

type orgArg struct {
	OrgID string `json:"org_id" jsonschema:"the organization's id, from list_projects (orgId)"`
}

type accountArg struct {
	orgArg
	AccountID string `json:"account_id" jsonschema:"the service account's id (sa-...), from list_service_accounts"`
}

type policyIDArg struct {
	orgArg
	PolicyID string `json:"policy_id" jsonschema:"a built-in policy (ViewerAccess, DeveloperAccess, AdminAccess, OwnerAccess) or the id of one of the organization's own"`
}

type writeIAMArgs struct {
	confirmArg
}

func iamTools() []entry {
	return append(iamPolicyTools(), iamAccountTools()...)
}

// iamBase is /api/orgs/{org}/iam/ for a caller that may act on an organisation: a connection limited to one project may not.
func (c *call) iamBase(orgID string) (string, error) {
	if c.caller.Project != "" {
		return "", errors.New("this connection is limited to one project, and policies and service accounts belong to the organization: use a connection that is not")
	}
	if !validID.MatchString(orgID) {
		return "", errors.New("org_id must be an organization id")
	}
	return iamAPI + url.PathEscape(orgID) + "/iam/", nil
}

// iamChange is one change a tool is about to make.
type iamChange struct {
	tool, org, target, token string
	// wouldDo says what the change does, for the person who is asked.
	wouldDo string
}

// boundTo ties the confirmation to the exact request: the route and a digest of its query and body, so a token
// shown for one document, key name or lifetime is not good for another.
func (change iamChange) boundTo(req iamRequest) (iamChange, error) {
	encoded, err := json.Marshal([]any{req.method, req.path, req.query, req.body})
	if err != nil {
		return change, fmt.Errorf("the change cannot be encoded: %w", err)
	}
	sum := sha256.Sum256(encoded)
	change.target += "#" + hex.EncodeToString(sum[:])
	return change, nil
}

// confirmChange makes a change ask twice. It returns the answer to hand back instead when the change is only
// being asked about, and an error when the token is not good.
func (c *call) confirmChange(ctx context.Context, change iamChange) (map[string]any, error) {
	target := confirmTarget{project: "org/" + change.org, id: change.target}
	if change.token != "" {
		if err := c.confirms.redeem(ctx, c.caller, change.token, change.tool, target); err != nil {
			return nil, err
		}
		c.stage = stageConfirmed
		return nil, nil
	}
	token, _, err := c.confirms.issue(ctx, c.caller, change.tool, target)
	if err != nil {
		return nil, err
	}
	c.stage = stageRequested
	return map[string]any{
		"confirmationRequired": true,
		"nothingChanged":       true,
		"wouldDo":              change.wouldDo,
		"confirmationToken":    token,
		"expiresInSeconds":     int(confirmTTL.Seconds()),
		"next": "Nothing was changed. Tell the user what would change and ask whether to go ahead. Only if they say yes, call " + change.tool +
			" again with the same arguments and confirmation_token set to this token. It works once, for this target only. The call that changes it is still judged by what the caller holds.",
	}, nil
}

func iamPath(c *call, orgID string, parts ...string) (string, error) {
	base, err := c.iamBase(orgID)
	if err != nil {
		return "", err
	}
	base += parts[0]
	for _, part := range parts[1:] {
		escaped, err := segment("an id", part)
		if err != nil {
			return "", err
		}
		base += "/" + escaped
	}
	return base, nil
}

// iamRead gets a collection (a trailing slash, as the routes are mounted) or one thing in it.
func iamRead(ctx context.Context, c *call, orgID string, parts ...string) (any, error) {
	path, err := iamPath(c, orgID, parts...)
	if err != nil {
		return nil, err
	}
	if len(parts) == 1 || parts[len(parts)-1] == segKeys || parts[len(parts)-1] == segPolicies {
		path += "/"
	}
	var out map[string]any
	if err := c.get(ctx, path, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// iamSend asks, then makes the change: it is the whole of every write tool.
func iamSend(ctx context.Context, c *call, change iamChange, req iamRequest) (any, error) {
	bound, err := change.boundTo(req)
	if err != nil {
		return nil, err
	}
	preview, err := c.confirmChange(ctx, bound)
	if preview != nil || err != nil {
		return preview, err
	}
	var out map[string]any
	if err := c.send(ctx, req.method, req.path, req.query, req.body, &out); err != nil {
		return nil, err
	}
	if out == nil {
		return req.done, nil
	}
	return out, nil
}

// iamRequest is the route a change calls, and what the tool answers when the route answers with nothing.
type iamRequest struct {
	method, path string
	query        url.Values
	body, done   any
}

func iamPolicyTools() []entry {
	return []entry{
		dark(features.IAM, tool("list_iam_policies", "The organization's policies: the built-in ones and its own, with their documents. Needs Admin.", readTool,
			func(ctx context.Context, c *call, in orgArg) (any, error) {
				return iamRead(ctx, c, in.OrgID, segPolicies)
			})),
		dark(features.IAM, tool("get_iam_policy", "One policy with its document, built-in or the organization's own. Needs Admin.", readTool,
			func(ctx context.Context, c *call, in policyIDArg) (any, error) {
				return iamRead(ctx, c, in.OrgID, segPolicies, in.PolicyID)
			})),
		dark(features.IAM, tool("create_iam_policy", "Create a policy of the organization: a document of allow and deny statements over actions and resources. "+
			"A caller cannot write a policy that allows more than they hold. Needs Admin."+changeNote, writeTool, createIAMPolicy)),
		dark(features.IAM, tool("edit_iam_policy", "Replace a policy's document with its next version. The policy keeps its id and whoever holds it. "+
			"Editing a policy with a deny that someone holds is for an Owner. Built-in policies are read-only."+changeNote, writeTool, editIAMPolicy)),
		dark(features.IAM, tool("delete_iam_policy", "Delete one of the organization's policies. It is refused while anyone holds it."+changeNote, writeTool, deleteIAMPolicy)),
	}
}

// policyTargetPrefix starts the target a confirmation token for a policy change is bound to.
const policyTargetPrefix = "policy:"

const changeNote = " It asks twice: the first call changes nothing and returns what would change with a confirmation_token; ask the user, then call again with the same arguments and that token."

type policyDocumentArgs struct {
	orgArg
	writeIAMArgs
	Name     string         `json:"name,omitempty" jsonschema:"the policy's name, 1 to 128 characters (create only)"`
	PolicyID string         `json:"policy_id,omitempty" jsonschema:"the policy to replace (edit only)"`
	Document map[string]any `json:"document" jsonschema:"{\"version\":1,\"statements\":[{\"effect\":\"allow\"|\"deny\",\"actions\":[\"app:Deploy\"],\"resources\":[\"project/prj-.../*\"]}]}"`
}

func createIAMPolicy(ctx context.Context, c *call, in policyDocumentArgs) (any, error) {
	path, err := iamPath(c, in.OrgID, segPolicies)
	if err != nil {
		return nil, err
	}
	change := iamChange{tool: "create_iam_policy", org: in.OrgID, target: policyTargetPrefix + in.Name, token: in.ConfirmationToken,
		wouldDo: fmt.Sprintf("create the policy %q with %d statements", in.Name, statementCount(in.Document))}
	return iamSend(ctx, c, change, iamRequest{method: http.MethodPost, path: path + "/", body: map[string]any{"name": in.Name, "document": in.Document}})
}

func editIAMPolicy(ctx context.Context, c *call, in policyDocumentArgs) (any, error) {
	path, err := iamPath(c, in.OrgID, segPolicies, in.PolicyID)
	if err != nil {
		return nil, err
	}
	change := iamChange{tool: "edit_iam_policy", org: in.OrgID, target: policyTargetPrefix + in.PolicyID, token: in.ConfirmationToken,
		wouldDo: fmt.Sprintf("replace the document of policy %s with one of %d statements; everyone who holds it is judged by the new one from the next request", in.PolicyID, statementCount(in.Document))}
	return iamSend(ctx, c, change, iamRequest{method: http.MethodPut, path: path, body: map[string]any{"document": in.Document}})
}

type deletePolicyArgs struct {
	policyIDArg
	writeIAMArgs
}

func deleteIAMPolicy(ctx context.Context, c *call, in deletePolicyArgs) (any, error) {
	path, err := iamPath(c, in.OrgID, segPolicies, in.PolicyID)
	if err != nil {
		return nil, err
	}
	change := iamChange{tool: "delete_iam_policy", org: in.OrgID, target: policyTargetPrefix + in.PolicyID, token: in.ConfirmationToken,
		wouldDo: "delete the policy " + in.PolicyID + ", which cannot be restored"}
	return iamSend(ctx, c, change, iamRequest{method: http.MethodDelete, path: path, done: map[string]any{keyDeleted: in.PolicyID}})
}

func statementCount(document map[string]any) int {
	statements, _ := document["statements"].([]any)
	return len(statements)
}
