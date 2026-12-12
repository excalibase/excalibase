package mcpserver

import (
	"context"
	"net/http"
)

type sharedVariableArgs struct {
	projectArg
	Name string `json:"name" jsonschema:"the variable's name: letters, digits and underscores, not starting with a digit, e.g. STRIPE_KEY"`
}

// sharedVariableBody is the write route's body.
type sharedVariableBody struct {
	Value string `json:"value"`
}

type sharedVariableSetArgs struct {
	sharedVariableArgs
	Value string `json:"value"`
}

// sharedVariableList is the route's answer read for its names; a value in it is dropped on decode, so
// none can reach the AI tool.
type sharedVariableList struct {
	Max       int `json:"max"`
	Variables []struct {
		Name string `json:"name"`
	} `json:"variables"`
}

const sharedVariableUse = "An app uses one by writing ${{ shared.NAME }} in a variable's value; nothing is added to an app that does not, " +
	"and an app's own variable of the same name is not replaced. The app picks the value up at its next deploy or restart, " +
	"and a deploy that names a variable the project does not have fails with that name."

type sharedVariableRemoved struct {
	Name    string `json:"name"`
	Deleted bool   `json:"deleted"`
	Note    string `json:"note"`
}

func sharedVariableTools() []entry {
	return []entry{
		tool("list_shared_variables", "The project's shared variables: values several of its apps can take by reference. Names only; a value is read in Studio. "+sharedVariableUse, readTool, listSharedVariables),
		tool("set_shared_variable", "Create or replace one shared variable of the project. The value is stored encrypted and never returned. "+sharedVariableUse+" "+secretWarning, writeTool, setSharedVariable),
		tool("delete_shared_variable", "Remove one shared variable. An app that still names it fails its next deploy.", writeTool, deleteSharedVariable),
	}
}

func sharedVariablePath(projectID, name string) (string, error) {
	escaped, err := segment("name", name)
	if err != nil {
		return "", err
	}
	return projectsAPI + projectID + "/shared-variables/" + escaped, nil
}

func listSharedVariables(ctx context.Context, c *call, in projectArg) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	var current sharedVariableList
	if err := c.get(ctx, projectsAPI+projectID+"/shared-variables/", nil, &current); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(current.Variables))
	for _, variable := range current.Variables {
		names = append(names, variable.Name)
	}
	return map[string]any{"variables": names, "max": current.Max, "note": sharedVariableUse}, nil
}

func setSharedVariable(ctx context.Context, c *call, in sharedVariableSetArgs) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	path, err := sharedVariablePath(projectID, in.Name)
	if err != nil {
		return nil, err
	}
	var saved struct {
		Created bool `json:"created"`
	}
	if err := c.send(ctx, http.MethodPut, path, nil, sharedVariableBody{Value: in.Value}, &saved); err != nil {
		return nil, err
	}
	return map[string]any{
		"name": in.Name, "set": true, "created": saved.Created,
		"note": "Next time, ask the user to set it in Studio so the value stays out of the conversation: " + studioOnly(c.settings.StudioURL, projectID)["sharedVariables"],
	}, nil
}

func deleteSharedVariable(ctx context.Context, c *call, in sharedVariableArgs) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	path, err := sharedVariablePath(projectID, in.Name)
	if err != nil {
		return nil, err
	}
	if err := c.send(ctx, http.MethodDelete, path, nil, nil, nil); err != nil {
		return nil, err
	}
	return sharedVariableRemoved{Name: in.Name, Deleted: true,
		Note: "An app that still names ${{ shared." + in.Name + " }} fails its next deploy until the variable is set again."}, nil
}
