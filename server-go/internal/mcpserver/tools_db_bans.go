package mcpserver

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/features"
)

// dbBans is the route's answer.
type dbBans struct {
	Mode          string        `json:"mode"`
	Max           int           `json:"max"`
	PublicEnabled bool          `json:"publicEnabled"`
	SingleHost    bool          `json:"singleHost,omitempty"`
	Bans          []dbBanAnswer `json:"bans"`
}

type dbBanAnswer struct {
	CIDR      string `json:"cidr"`
	Reason    string `json:"reason"`
	Origin    string `json:"origin"`
	Note      string `json:"note"`
	CreatedAt string `json:"createdAt"`
	ExpiresAt string `json:"expiresAt"`
	Hits      int64  `json:"hits"`
}

const dbBansNote = "mode is enforced (the addresses are refused at the public port), stored (the project's allow-list wins, so the bans wait behind it) or host-only (a single host has no public port to block at). " +
	"Blocking and lifting an address is a decision made in Studio, not through MCP."

func dbBansTools() []entry {
	return []entry{
		dark(features.DBGuard, tool("get_db_bans", "The client addresses blocked at the project's public database port: each with when it lapses and "+
			"who placed it, and whether the blocks are enforced.", readTool, getDBBans)),
	}
}

func getDBBans(ctx context.Context, c *call, in projectArg) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	var current dbBans
	if err := c.get(ctx, projectsAPI+projectID+"/db-endpoint/bans/", nil, &current); err != nil {
		return nil, err
	}
	bans := current.Bans
	if bans == nil {
		bans = []dbBanAnswer{}
	}
	return map[string]any{"mode": current.Mode, "max": current.Max, "publicEnabled": current.PublicEnabled,
		"singleHost": current.SingleHost, "bans": bans, "note": dbBansNote}, nil
}
