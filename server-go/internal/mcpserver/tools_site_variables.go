package mcpserver

import (
	"context"
	"net/http"
)

type siteVariableArgs struct {
	siteArgs
	Name string `json:"name" jsonschema:"the variable's name: letters, digits and underscores, not starting with a digit; names starting EXCALIBASE_ are the platform's"`
}

type siteVariableSetArgs struct {
	siteVariableArgs
	Value string `json:"value" jsonschema:"the plain value, at most 5 KB. ${{ shared.NAME }} takes a project shared variable instead, so the secret stays out of this conversation"`
}

type siteVariableBody struct {
	Value string `json:"value"`
}

const siteVariablesKey = "variables"

const siteVariableUse = "Variables belong to a server-rendered site (kind server) and reach its code with the site's next deploy or rollback. " +
	"They are plain values, visible to anyone who can read the site; a static site has none. Build variables are different: connect_site_repo's build_env, public in the built files."

const siteVariableShared = "To use a project shared variable, write ${{ shared.NAME }} as the value (see list_shared_variables): it is resolved when the site is published, " +
	"bound as a secret, and never kept in the site's deploys. Not allowed in build_env."

func siteVariableTools() []entry {
	return []entry{
		tool("list_site_variables", "A server site's variables with their values, as written (a ${{ shared.NAME }} reference is not resolved). "+siteVariableUse, readTool, listSiteVariables),
		tool("set_site_variable", "Create or replace one variable of a server site and keep the others. "+siteVariableUse+" "+siteVariableShared+" "+secretWarning, writeTool, setSiteVariable),
		tool("delete_site_variable", "Remove one variable of a server site. The code stops seeing it with the next deploy.", writeTool, deleteSiteVariable),
	}
}

func siteVariablePath(c *call, in siteVariableArgs) (string, error) {
	base, err := sitePath(c, in.ProjectID, in.SiteID)
	if err != nil {
		return "", err
	}
	escaped, err := segment("name", in.Name)
	if err != nil {
		return "", err
	}
	return base + "/env/" + escaped, nil
}

func listSiteVariables(ctx context.Context, c *call, in siteArgs) (any, error) {
	base, err := sitePath(c, in.ProjectID, in.SiteID)
	if err != nil {
		return nil, err
	}
	var current struct {
		Vars map[string]string `json:"vars"`
	}
	if err := c.get(ctx, base+"/env", nil, &current); err != nil {
		return nil, siteFailure(err)
	}
	if current.Vars == nil {
		current.Vars = map[string]string{}
	}
	return map[string]any{siteVariablesKey: current.Vars, "note": siteVariableUse}, nil
}

func setSiteVariable(ctx context.Context, c *call, in siteVariableSetArgs) (any, error) {
	path, err := siteVariablePath(c, in.siteVariableArgs)
	if err != nil {
		return nil, err
	}
	if err := c.send(ctx, http.MethodPut, path, nil, siteVariableBody{Value: in.Value}, nil); err != nil {
		return nil, siteFailure(err)
	}
	return map[string]any{"name": in.Name, "set": true, "note": "The site's code sees it from its next deploy or rollback."}, nil
}

func deleteSiteVariable(ctx context.Context, c *call, in siteVariableArgs) (any, error) {
	path, err := siteVariablePath(c, in)
	if err != nil {
		return nil, err
	}
	if err := c.send(ctx, http.MethodDelete, path, nil, nil, nil); err != nil {
		return nil, siteFailure(err)
	}
	return map[string]any{"name": in.Name, keyDeleted: true, "note": "The site's code stops seeing it with its next deploy."}, nil
}
