package mcpserver

import (
	"context"
	"errors"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/features"
)

type setAppPreviewModeArgs struct {
	appArgs
	Mode string `json:"mode" jsonschema:"off, or pull-requests (one preview per open pull request from the same repository; a fork never gets one)"`
}

type removeAppPreviewArgs struct {
	appArgs
	PreviewID string `json:"preview_id" jsonschema:"the preview's id (list_app_previews)"`
}

// appPreviewTools are dark behind apppreviews (EXC-660). The routes enforce the roles: a mode needs Developer, a removal
// Developer. What widens a preview (opt-ins, variables, secrets, database access) is an Admin's choice in Studio, never a tool.
func appPreviewTools() []entry {
	return []entry{
		dark(features.AppPreviews, tool("list_app_previews", "A git-connected app's previews: one per open pull request, each at its own "+
			"unguessable link, with its status and commit, the preview mode and how many of the plan's previews the project uses. "+
			"A preview runs the pull request's code with none of the app's variables or secrets unless an Admin lists them in Studio. "+
			"databaseRead says whether an Admin let previews read the project's database through a read-only login; only an Admin turns that on, in Studio.",
			readTool, listAppPreviews)),
		dark(features.AppPreviews, tool("set_app_preview_mode", "Choose whether pull requests of a git-connected app get a preview: off or pull-requests. "+
			"A preview is a running container, so a pull request from a fork never gets one. Turning previews off stops new ones; "+
			"existing previews go when their pull request closes or with remove_app_preview.", writeTool, setAppPreviewMode)),
		dark(features.AppPreviews, tool("remove_app_preview", "Take one preview down now: its link stops working and its container is deleted. "+
			"A later push to the pull request makes it again.", writeTool, removeAppPreview)),
	}
}

// appPreviewFailure names what a refusal on a preview route means for an app.
func appPreviewFailure(err error) error {
	if isStatus(err, http.StatusNotFound) {
		return errors.New("not found: the app or preview does not exist, or previews of apps are not available on this install")
	}
	return err
}

func appPreviewPath(c *call, in appArgs) (string, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return "", err
	}
	path, err := appPath(projectID, in.AppID)
	if err != nil {
		return "", err
	}
	return path + "/previews", nil
}

// previewOverview is what a preview route answers, without the variables an Admin lists: the
// tool shows the previews, never what a preview is given.
type previewOverview struct {
	Mode string `json:"mode"`
	// DatabaseRead is whether an Admin let previews read the project's database; the tool only shows it.
	DatabaseRead bool             `json:"databaseRead"`
	Previews     []map[string]any `json:"previews"`
	Used         int              `json:"used"`
	Max          int              `json:"max"`
}

func listAppPreviews(ctx context.Context, c *call, in appArgs) (any, error) {
	path, err := appPreviewPath(c, in)
	if err != nil {
		return nil, err
	}
	overview := previewOverview{Previews: []map[string]any{}}
	if err := c.get(ctx, path, nil, &overview); err != nil {
		return nil, appPreviewFailure(err)
	}
	return overview, nil
}

func setAppPreviewMode(ctx context.Context, c *call, in setAppPreviewModeArgs) (any, error) {
	path, err := appPreviewPath(c, in.appArgs)
	if err != nil {
		return nil, err
	}
	var overview previewOverview
	if err := c.send(ctx, http.MethodPut, path+"/mode", nil, map[string]string{"mode": in.Mode}, &overview); err != nil {
		return nil, appPreviewFailure(err)
	}
	return overview, nil
}

func removeAppPreview(ctx context.Context, c *call, in removeAppPreviewArgs) (any, error) {
	path, err := appPreviewPath(c, in.appArgs)
	if err != nil {
		return nil, err
	}
	previewID, err := segment("preview_id", in.PreviewID)
	if err != nil {
		return nil, err
	}
	if err := c.send(ctx, http.MethodDelete, path+"/"+previewID, nil, nil, nil); err != nil {
		return nil, appPreviewFailure(err)
	}
	return removedPreview{Removed: previewID}, nil
}

// removedPreview is what a removal answers: the one id gone.
type removedPreview struct {
	Removed string `json:"removed"`
}
