package mcpserver

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/excalibase/provisioning-poc/internal/features"
)

// Held backups (EXC-944): what an org's removed databases left, kept for a while. A tool lists them and restores one
// into a NEW database of its project; it never overwrites a database or a file. The download link is deliberately not a
// tool: a signed link to a customer's whole database does not belong in an AI conversation, so Studio and the API hand
// it to the person.

const (
	heldBackupsSegment = "/retained-backups"
	restoreHeldPoll    = "The new database is built and loaded in the background and can take minutes. Call list_project_services with the project id every few " +
		"seconds: it is RESTORING while it loads and ACTIVE when it is ready. If the load fails it is removed and the project says why. Nothing existing is changed."
)

type heldBackupArgs struct {
	orgArg
	BackupID     string `json:"backup_id" jsonschema:"the held backup's id (hb-...), from list_held_backups"`
	DatabaseName string `json:"database_name,omitempty" jsonschema:"a name for the new database, unique in the project; needed once the project already holds a database"`
}

func heldBackupTools() []entry {
	return []entry{
		dark(features.ProjectContainers, tool("list_held_backups", "List the backups an organization holds for databases that were removed from its projects, each with its project, kind, size, "+
			"when it expires and whether it is restorable (a new database can be loaded from it) and downloadable. Org owners and admins only. Read-only.", readTool, listHeldBackups)),
		dark(features.ProjectContainers, tool("restore_held_backup", "Restore a held backup into a NEW database of the project it came from; the old data and every existing database are left alone. "+
			"It is a new database, so it spends the org's plan budget and credit like add_project_database, and it is refused while the org is suspended, out of credit or at its plan limit. "+
			"Tell the user which backup and which project, and have them confirm first. Org owners and admins only. "+restoreHeldPoll, writeTool, restoreHeldBackup)),
	}
}

// heldBackupsBase is the held-backups route of an org, for a caller that may act on an organisation.
func (c *call) heldBackupsBase(orgID string) (string, error) {
	if c.caller.Project != "" {
		return "", boundRefusal(c.caller.Project)
	}
	if !validID.MatchString(orgID) {
		return "", errors.New("org_id must be an organization id")
	}
	return iamAPI + url.PathEscape(orgID) + heldBackupsSegment, nil
}

func listHeldBackups(ctx context.Context, c *call, in orgArg) (any, error) {
	base, err := c.heldBackupsBase(in.OrgID)
	if err != nil {
		return nil, err
	}
	var held map[string]any
	if err := c.get(ctx, base, nil, &held); err != nil {
		return nil, err
	}
	if held == nil {
		held = map[string]any{"backups": []any{}}
	}
	return held, nil
}

func restoreHeldBackup(ctx context.Context, c *call, in heldBackupArgs) (any, error) {
	base, err := c.heldBackupsBase(in.OrgID)
	if err != nil {
		return nil, err
	}
	if !validID.MatchString(in.BackupID) {
		return nil, errors.New("backup_id must be a held backup id")
	}
	var started map[string]any
	if err := c.send(ctx, http.MethodPost, base+"/"+url.PathEscape(in.BackupID)+"/restore", nil, map[string]any{"databaseName": in.DatabaseName}, &started); err != nil {
		return nil, err
	}
	if started == nil {
		started = map[string]any{}
	}
	started["poll"] = restoreHeldPoll
	return started, nil
}
