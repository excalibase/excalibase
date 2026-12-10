package mcpserver

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"github.com/excalibase/provisioning-poc/internal/features"
)

const accountTargetPrefix = "account:"

type accountWrite struct {
	accountArg
	writeIAMArgs
}

type createAccountArgs struct {
	orgArg
	writeIAMArgs
	Name string `json:"name" jsonschema:"a lowercase slug of 2 to 40 characters"`
}

type accountKeyArgs struct {
	accountArg
	writeIAMArgs
	Name          string `json:"name,omitempty" jsonschema:"what the key is for"`
	ExpiresInDays int    `json:"expires_in_days,omitempty" jsonschema:"1 to 365; 90 when left out"`
}

type revokeAccountKeyArgs struct {
	accountArg
	writeIAMArgs
	KeyID string `json:"key_id" jsonschema:"the key's id (EXSK...), from list_service_account_keys"`
}

type accountPolicyArgs struct {
	accountArg
	writeIAMArgs
	Policy string `json:"policy" jsonschema:"a built-in policy or the id of one of the organization's own"`
	Scope  string `json:"scope" jsonschema:"* for the whole organization, or project/{project id}"`
}

func iamAccountTools() []entry {
	return []entry{
		dark(features.IAM, tool("list_service_accounts", "The organization's service accounts (machine identities). Needs Admin.", readTool,
			func(ctx context.Context, c *call, in orgArg) (any, error) {
				return iamRead(ctx, c, in.OrgID, segAccounts)
			})),
		dark(features.IAM, tool("list_service_account_keys", "A service account's keys: ids, names, expiry, last use and status. Never a secret. Needs Admin.", readTool,
			func(ctx context.Context, c *call, in accountArg) (any, error) {
				return iamRead(ctx, c, in.OrgID, segAccounts, in.AccountID, segKeys)
			})),
		dark(features.IAM, tool("list_service_account_policies", "What a service account holds: policies and where each applies. Needs Admin.", readTool,
			func(ctx context.Context, c *call, in accountArg) (any, error) {
				return iamRead(ctx, c, in.OrgID, segAccounts, in.AccountID, segPolicies)
			})),
		dark(features.IAM, tool("create_service_account", "Create a service account with no access and no key."+changeNote, writeTool, createServiceAccount)),
		dark(features.IAM, tool("delete_service_account", "Delete a service account and its keys. An account that holds more than the caller does is for an Owner."+changeNote, writeTool, deleteServiceAccount)),
		dark(features.IAM, tool("disable_service_account", "Stop a service account's keys from working."+changeNote, writeTool, accountSwitch("disable_service_account", "disable"))),
		dark(features.IAM, tool("enable_service_account", "Let a disabled service account's keys work again."+changeNote, writeTool, accountSwitch("enable_service_account", verbEnable))),
		dark(features.IAM, tool("create_service_account_key", "Make a key for a service account. The answer carries the secret once; it is never shown again and is not kept in any log. "+
			"The key acts as the account, so the caller must hold everything the account holds."+changeNote, writeTool, createServiceAccountKey)),
		dark(features.IAM, tool("revoke_service_account_key", "Revoke one key of a service account at once."+changeNote, writeTool, revokeServiceAccountKey)),
		dark(features.IAM, tool("attach_service_account_policy", "Give a service account a policy. A caller gives only what they hold, and owner-level power is for an Owner."+changeNote, writeTool, attachAccountPolicy)),
		dark(features.IAM, tool("detach_service_account_policy", "Take a policy from a service account. Lifting a deny is for an Owner."+changeNote, writeTool, detachAccountPolicy)),
	}
}

func createServiceAccount(ctx context.Context, c *call, in createAccountArgs) (any, error) {
	path, err := iamPath(c, in.OrgID, segAccounts)
	if err != nil {
		return nil, err
	}
	change := iamChange{tool: "create_service_account", org: in.OrgID, target: accountTargetPrefix + in.Name, token: in.ConfirmationToken,
		wouldDo: fmt.Sprintf("create the service account %q with no access and no key", in.Name)}
	return iamSend(ctx, c, change, iamRequest{method: http.MethodPost, path: path + "/", body: map[string]any{"name": in.Name}})
}

func deleteServiceAccount(ctx context.Context, c *call, in accountWrite) (any, error) {
	path, err := iamPath(c, in.OrgID, segAccounts, in.AccountID)
	if err != nil {
		return nil, err
	}
	change := iamChange{tool: "delete_service_account", org: in.OrgID, target: accountTargetPrefix + in.AccountID, token: in.ConfirmationToken,
		wouldDo: "delete the service account " + in.AccountID + " and every key it has, which cannot be restored"}
	return iamSend(ctx, c, change, iamRequest{method: http.MethodDelete, path: path, done: map[string]any{keyDeleted: in.AccountID}})
}

func accountSwitch(name, verb string) func(context.Context, *call, accountWrite) (any, error) {
	return func(ctx context.Context, c *call, in accountWrite) (any, error) {
		path, err := iamPath(c, in.OrgID, segAccounts, in.AccountID)
		if err != nil {
			return nil, err
		}
		change := iamChange{tool: name, org: in.OrgID, target: accountTargetPrefix + in.AccountID, token: in.ConfirmationToken,
			wouldDo: fmt.Sprintf("%s the service account %s: its keys %s", verb, in.AccountID, map[string]string{"disable": "stop working", "enable": "work again"}[verb])}
		return iamSend(ctx, c, change, iamRequest{method: http.MethodPost, path: path + "/" + verb, done: map[string]any{verb + "d": in.AccountID}})
	}
}

func createServiceAccountKey(ctx context.Context, c *call, in accountKeyArgs) (any, error) {
	path, err := iamPath(c, in.OrgID, segAccounts, in.AccountID, segKeys)
	if err != nil {
		return nil, err
	}
	body := map[string]any{"name": in.Name}
	if in.ExpiresInDays != 0 {
		body["expiresInDays"] = in.ExpiresInDays
	}
	change := iamChange{tool: "create_service_account_key", org: in.OrgID, target: "key:" + in.AccountID, token: in.ConfirmationToken,
		wouldDo: "make a key for the service account " + in.AccountID + "; its secret is shown once"}
	return iamSend(ctx, c, change, iamRequest{method: http.MethodPost, path: path + "/", body: body})
}

func revokeServiceAccountKey(ctx context.Context, c *call, in revokeAccountKeyArgs) (any, error) {
	path, err := iamPath(c, in.OrgID, segAccounts, in.AccountID, segKeys, in.KeyID)
	if err != nil {
		return nil, err
	}
	change := iamChange{tool: "revoke_service_account_key", org: in.OrgID, target: "key:" + in.KeyID, token: in.ConfirmationToken,
		wouldDo: "revoke the key " + in.KeyID + ": whatever uses it is refused from the next request, and a revoked key cannot be restored"}
	return iamSend(ctx, c, change, iamRequest{method: http.MethodDelete, path: path, done: map[string]any{keyRevoked: in.KeyID}})
}

func attachAccountPolicy(ctx context.Context, c *call, in accountPolicyArgs) (any, error) {
	path, err := iamPath(c, in.OrgID, segAccounts, in.AccountID, segPolicies)
	if err != nil {
		return nil, err
	}
	change := iamChange{tool: "attach_service_account_policy", org: in.OrgID, target: "attach:" + in.AccountID + ":" + in.Policy + ":" + in.Scope, token: in.ConfirmationToken,
		wouldDo: fmt.Sprintf("give the service account %s the policy %s at %s", in.AccountID, in.Policy, in.Scope)}
	return iamSend(ctx, c, change, iamRequest{method: http.MethodPost, path: path + "/", body: map[string]any{"policy": in.Policy, "scope": in.Scope}, done: map[string]any{"attached": in.Policy}})
}

func detachAccountPolicy(ctx context.Context, c *call, in accountPolicyArgs) (any, error) {
	path, err := iamPath(c, in.OrgID, segAccounts, in.AccountID, segPolicies, in.Policy)
	if err != nil {
		return nil, err
	}
	change := iamChange{tool: "detach_service_account_policy", org: in.OrgID, target: "detach:" + in.AccountID + ":" + in.Policy + ":" + in.Scope, token: in.ConfirmationToken,
		wouldDo: fmt.Sprintf("take the policy %s at %s from the service account %s", in.Policy, in.Scope, in.AccountID)}
	return iamSend(ctx, c, change, iamRequest{method: http.MethodDelete, path: path, query: url.Values{"scope": {in.Scope}}, done: map[string]any{"detached": in.Policy}})
}
