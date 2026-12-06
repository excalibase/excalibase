package mcpserver

import (
	"context"
	"fmt"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/features"
)

type promoteReplicaArgs struct {
	projectArg
	ReplicaID string `json:"replica_id" jsonschema:"the read replica's project id, from the database's replica list"`
	confirmArg
}

func readReplicaTools() []entry {
	return []entry{
		dark(features.ReadReplicas, tool("promote_read_replica", "Promote one read replica of the project's database to a standalone database of its own. "+
			"It is one way: the replica stops following its source, can no longer be a replica, gets its own credentials, and counts as a project of its own against the plan. "+
			"Writes to the source stop reaching it from then on. Admins only."+confirmNote, writeTool, promoteReadReplica)),
	}
}

// replicaListed is one replica as the list route shows it.
type replicaListed struct {
	ProjectID   string `json:"projectId"`
	ProjectName string `json:"projectName"`
	Status      string `json:"status"`
	Lag         *struct {
		Streaming bool    `json:"streaming"`
		Bytes     int64   `json:"bytes"`
		Seconds   float64 `json:"seconds"`
	} `json:"lag"`
}

func promoteReadReplica(ctx context.Context, c *call, in promoteReplicaArgs) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	replicaID, err := segment("replica_id", in.ReplicaID)
	if err != nil {
		return nil, err
	}
	preview, err := c.guard(ctx, destruction{
		tool: "promote_read_replica", target: confirmTarget{projectID, in.ReplicaID}, token: in.ConfirmationToken,
		describe: func(ctx context.Context) (string, error) {
			var listed []replicaListed
			if err := c.get(ctx, provisionAPI+projectID+"/replicas/", nil, &listed); err != nil {
				return "", err
			}
			for _, replica := range listed {
				if replica.ProjectID == in.ReplicaID {
					return describePromotion(replica), nil
				}
			}
			return "", fmt.Errorf("no read replica %q on this project's database", in.ReplicaID)
		},
	})
	if preview != nil || err != nil {
		return preview, err
	}
	var promoted map[string]any
	if err := c.send(ctx, http.MethodPost, provisionAPI+projectID+"/replicas/"+replicaID+"/promote", nil, nil, &promoted); err != nil {
		return nil, err
	}
	return promoted, nil
}

func describePromotion(replica replicaListed) string {
	behind := "its lag could not be read"
	if replica.Lag != nil {
		behind = fmt.Sprintf("it is %d bytes and %.1f seconds behind the source; writes the source took after that are lost to it", replica.Lag.Bytes, replica.Lag.Seconds)
	}
	return fmt.Sprintf("the read replica %q (%s, %s) becomes a standalone database and cannot be made a replica again: %s. It stops following its source and gets its own credentials, and counts as a project of its own against the plan",
		replica.ProjectName, replica.ProjectID, replica.Status, behind)
}
