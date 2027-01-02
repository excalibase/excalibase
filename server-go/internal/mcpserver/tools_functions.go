package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
)

type functionFile struct {
	Path    string `json:"path" jsonschema:"file path inside the function, e.g. index.ts"`
	Content string `json:"content"`
}

type deployFunctionArgs struct {
	projectArg
	ID          string         `json:"id" jsonschema:"the function's slug, unique in the project"`
	Name        string         `json:"name,omitempty"`
	Description string         `json:"description,omitempty"`
	Files       []functionFile `json:"files" jsonschema:"the source files; index.ts is the entry point"`
	VerifyJWT   *bool          `json:"verify_jwt,omitempty" jsonschema:"false lets unauthenticated callers in (webhooks that check their own signature); true when left out"`
}

type functionSecretArgs struct {
	projectArg
	Key   string `json:"key" jsonschema:"the secret's name, read in the function as an environment variable"`
	Value string `json:"value"`
}

// functionView is a function without its source.
type functionView struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Description  string `json:"description,omitempty"`
	Version      int    `json:"version"`
	Active       bool   `json:"active"`
	VerifyJwt    *bool  `json:"verifyJwt,omitempty"`
	RuntimeShape string `json:"runtimeShape,omitempty"`
	Kind         string `json:"kind,omitempty"`
	// Broken is a record that cannot be read: delete it, or deploy it again.
	Broken bool `json:"broken,omitempty"`
}

// deployedView is a deployed function and whether it was created or replaced one of the same id.
type deployedView struct {
	functionView
	Outcome string `json:"outcome"`
}

type functionIDArgs struct {
	projectArg
	ID string `json:"id" jsonschema:"the edge function's id (list_functions)"`
}

type outboundHostsArgs struct {
	projectArg
	Add    []string `json:"add,omitempty" jsonschema:"hosts to allow, e.g. [\"api.stripe.com\"]"`
	Remove []string `json:"remove,omitempty" jsonschema:"hosts to stop allowing"`
}

// functionsSegment is the project route the function tools act on.
const functionsSegment = "/functions/"

// functionContract is what deploy_function's caller must write and how the function is reached (EXC-640).
const functionContract = "index.ts must use export default (req: Request) => Response (async is fine); a file with only named exports is refused. " +
	"To run it on a schedule (UTC; Postgres projects only, at most once a minute), index.ts also has import { cronJobs } from \"@excalibase/server\"; const crons = cronJobs(); " +
	"crons.interval(\"job\", { minutes: 5 }, { moduleName: \"<this id>\", exportName: \"default\" }, {}); or crons.cron(\"job\", \"0 6 * * 1\", ...) or crons.daily(\"job\", { hourUTC: 6, minuteUTC: 0 }, ...); each run posts {\"args\": ...}. " +
	"The function answers POST /functions/v1/{projectId}/{id} with the caller's token. " +
	"The SDK's db.functions.<id>(args), or db.functions.<a>.<b>(args) for an id \"a.b\", sends {\"args\": ...} as the body and returns data from a {\"data\": ...} answer; " +
	"failures and console output are in get_logs source=function."

const secretWarning = "WARNING: the value passes through this conversation and the AI tool's logs. Prefer asking the user to set it in Studio " +
	"(Edge Functions → Secrets); use this only for a test value or when the user explicitly asks."

func functionTools() []entry {
	return []entry{
		tool("list_functions", "List the project's edge functions. One marked broken has a stored record that cannot be read: delete it, or deploy it again.", readTool, listFunctions),
		tool("deploy_function", "Create an edge function from its source files and deploy it. An id that exists already is replaced: its old code is gone, so look with list_functions first if it should be a new one; the answer's outcome says created or replaced. "+functionContract+
			" "+functionSecretsWarning+" Functions are for APIs and webhooks, not web pages: an answer typed HTML, XHTML, SVG, any XML or multipart is served as text/plain, and every answer carries a sandboxing Content-Security-Policy (script-src 'self', no forms, no same-origin access), so a page's inline scripts never run and its forms cannot submit. Host a web page as a container app (create_app).", writeTool, deployFunction),
		tool("delete_function", "Delete one edge function: it stops answering at once."+confirmNote, writeTool, deleteFunction),
		tool("set_function_outbound_hosts", "Allow or stop allowing outside hosts the project's edge functions may call (fetch); anything not listed is blocked. "+
			"Hosts already on the list stay unless removed. The functions are redeployed with the new list.", writeTool, setFunctionOutboundHosts),
		tool("set_function_secret", "Set a secret the project's edge functions read as an environment variable. The value is never returned. "+secretWarning, writeTool, setFunctionSecret),
	}
}

type deleteFunctionArgs struct {
	functionIDArgs
	confirmArg
}

func deleteFunction(ctx context.Context, c *call, in deleteFunctionArgs) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	id, err := segment("id", in.ID)
	if err != nil {
		return nil, err
	}
	preview, err := c.guard(ctx, destruction{
		tool: "delete_function", target: confirmTarget{projectID, in.ID}, token: in.ConfirmationToken,
		describe: func(ctx context.Context) (string, error) {
			functions := []functionView{}
			if err := c.get(ctx, projectsAPI+projectID+functionsSegment, nil, &functions); err != nil {
				return "", err
			}
			for _, function := range functions {
				if function.ID == in.ID {
					return fmt.Sprintf("the edge function %q (%s, version %d), with its source: it stops answering at once and its code cannot be brought back",
						function.Name, function.ID, function.Version), nil
				}
			}
			return "", fmt.Errorf("no function %q in this project: list_functions shows them", in.ID)
		},
	})
	if preview != nil || err != nil {
		return preview, err
	}
	if err := c.send(ctx, http.MethodDelete, projectsAPI+projectID+functionsSegment+id+"/", nil, nil, nil); err != nil {
		return nil, err
	}
	return map[string]any{"deleted": in.ID}, nil
}

func setFunctionOutboundHosts(ctx context.Context, c *call, in outboundHostsArgs) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	if len(in.Add)+len(in.Remove) == 0 {
		return nil, errors.New("name hosts to add or remove")
	}
	egressPath := projectsAPI + projectID + "/functions/egress"
	var current struct {
		AllowedHosts []string `json:"allowedHosts"`
	}
	if err := c.get(ctx, egressPath, nil, &current); err != nil {
		return nil, err
	}
	// The server stores a host with its port (api.example.org:443), so a host to remove is read the same way (EXC-1069).
	removed := edgefn.MergeEgressHosts(in.Remove)
	hosts := make([]string, 0, len(current.AllowedHosts)+len(in.Add))
	for _, host := range append(slices.Clone(current.AllowedHosts), in.Add...) {
		if !slices.Contains(removed, withDefaultPort(host)) && !slices.Contains(hosts, host) {
			hosts = append(hosts, host)
		}
	}
	var saved map[string]any
	if err := c.send(ctx, http.MethodPut, egressPath, nil, map[string]any{"allowedHosts": hosts}, &saved); err != nil {
		return nil, err
	}
	return map[string]any{"egress": saved, "note": "effectiveHosts is what a function may reach: the operator defaults plus the project's list."}, nil
}

// withDefaultPort reads a host the way the server stores it: an entry without a port means 443.
func withDefaultPort(host string) string { return edgefn.MergeEgressHosts([]string{host})[0] }

func listFunctions(ctx context.Context, c *call, in projectArg) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	functions := []functionView{}
	if err := c.get(ctx, projectsAPI+projectID+functionsSegment, nil, &functions); err != nil {
		return nil, err
	}
	return map[string]any{
		"functions": functions,
		"invokeUrl": strings.TrimRight(c.settings.PublicBaseURL, "/") + "/functions/v1/" + projectID + "/<function id>",
	}, nil
}

func deployFunction(ctx context.Context, c *call, in deployFunctionArgs) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	if in.ID == "" || len(in.Files) == 0 {
		return nil, fmt.Errorf("id and at least one file are required")
	}
	name := in.Name
	if name == "" {
		name = in.ID
	}
	body := map[string]any{"id": in.ID, "name": name, "description": in.Description, "files": in.Files}
	if in.VerifyJWT != nil {
		body["verifyJwt"] = *in.VerifyJWT
	}
	var deployed deployedView
	if err := c.send(ctx, http.MethodPost, projectsAPI+projectID+functionsSegment, nil, body, &deployed); err != nil {
		return nil, err
	}
	return map[string]any{keyFunction: deployed.functionView, "outcome": deployed.Outcome}, nil
}

const keyFunction = "function"

func setFunctionSecret(ctx context.Context, c *call, in functionSecretArgs) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	if in.Key == "" {
		return nil, fmt.Errorf("key is required")
	}
	body := map[string]string{"key": in.Key, "value": in.Value}
	if err := c.send(ctx, http.MethodPost, projectsAPI+projectID+"/functions/secrets", nil, body, nil); err != nil {
		return nil, err
	}
	return map[string]any{
		"key": in.Key, "set": true,
		"note": "Next time, ask the user to set secrets in Studio so the value stays out of the conversation: " + studioOnly(c.settings.StudioURL, projectID)["functionSecrets"],
	}, nil
}
