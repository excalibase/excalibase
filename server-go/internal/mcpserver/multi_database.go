package mcpserver

import (
	"context"
	"errors"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/features"
)

// multiDatabaseNote is said wherever a project holds more than one database, and in the text of every tool that writes
// to one: an id alone is easy to mistake for its sibling's.
const multiDatabaseNote = "This project holds more than one database. Before any write, tell the user the database's name and id and have them confirm it; " +
	"an id alone is not enough to tell the databases apart."

// confirmDatabaseText is added to the description of a tool that writes to one database.
const confirmDatabaseText = " If the project holds more than one database (list_projects shows a database block and a container for each), " +
	"confirm the database's name with the user before the write."

// databaseLabel is a database named beside its id.
type databaseLabel struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	DatabaseName string `json:"databaseName,omitempty"`
}

// containerLabel is a project and every database it holds.
type containerLabel struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Databases []databaseLabel `json:"databases"`
}

type containerRow struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Services []struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"services"`
}

// siblingGroups maps each database that shares its project with another to its project and all of that project's
// databases. It is empty, and nothing is read, while FEATURE_MULTI_DATABASE is off or the connection is limited to one
// database; a project of one database is not in it, so nothing about it changes. A list that cannot be read is an error.
func siblingGroups(ctx context.Context, c *call) (map[string]*containerLabel, error) {
	if c.caller.Project != "" || !features.Enabled(ctx, c.settings.Features, features.MultiDatabase) {
		return nil, nil
	}
	var rows []containerRow
	if err := c.get(ctx, projectsAPI[:len(projectsAPI)-1], nil, &rows); err != nil {
		var routeErr *RouteError
		if errors.As(err, &routeErr) && routeErr.Status == http.StatusNotFound {
			return nil, nil // project containers are off: databases are not grouped
		}
		return nil, err
	}
	return groupsOf(rows), nil
}

// groupsOf maps each database of a project that holds two or more to that project's label.
func groupsOf(rows []containerRow) map[string]*containerLabel {
	groups := map[string]*containerLabel{}
	for _, row := range rows {
		label := &containerLabel{ID: row.ID, Name: row.Name, Databases: []databaseLabel{}}
		for _, service := range row.Services {
			if service.Kind == databaseSource {
				label.Databases = append(label.Databases, databaseLabel{ID: service.ID, Name: service.Name})
			}
		}
		if len(label.Databases) < 2 {
			continue
		}
		for _, database := range label.Databases {
			groups[database.ID] = label
		}
	}
	return groups
}

// labelOf is the database's own label inside its group.
func labelOf(group *containerLabel, databaseID string) databaseLabel {
	for _, database := range group.Databases {
		if database.ID == databaseID {
			return database
		}
	}
	return databaseLabel{ID: databaseID}
}

// writeLabel is what a write's answer says about the database it ran on, found before the write runs: nothing
// after a write may fail it. The zero value says nothing (one database, or the flag off).
type writeLabel struct {
	database  databaseLabel
	container *containerLabel
}

// labelBeforeWrite looks the database's name up. An error is returned before anything is written, so a lookup that
// fails runs nothing.
func labelBeforeWrite(ctx context.Context, c *call, projectID string) (writeLabel, error) {
	groups, err := siblingGroups(ctx, c)
	if err != nil || groups[projectID] == nil {
		return writeLabel{}, err
	}
	return writeLabel{database: labelOf(groups[projectID], projectID), container: groups[projectID]}, nil
}

// annotate adds the database to the answer of a write. It reads nothing.
func (l writeLabel) annotate(out any) any {
	if answer, ok := out.(map[string]any); ok && l.container != nil {
		answer["database"] = l.database
		answer["container"] = l.container
	}
	return out
}

// addDatabaseLabel names the database in get_project_info once its project holds several.
func addDatabaseLabel(ctx context.Context, c *call, projectID string, out map[string]any) error {
	groups, err := siblingGroups(ctx, c)
	if err != nil || groups[projectID] == nil {
		return err
	}
	out["database"] = labelOf(groups[projectID], projectID)
	out["container"] = groups[projectID]
	out["note"] = multiDatabaseNote
	return nil
}
