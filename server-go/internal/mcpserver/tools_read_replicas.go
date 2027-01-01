package mcpserver

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

type replicaPromotionArgs struct {
	projectArg
	ReplicaID string `json:"replica_id" jsonschema:"the read replica's project id"`
}

// replicasPath is the part of a provisioning route between a project and one of its read replicas.
const replicasPath = "/replicas/"

const promotionPollHint = "The promotion runs in the background. Call get_read_replica_promotion with this project_id and replica_id every few seconds until state is done or failed; " +
	"failed can be started again with promote_read_replica."

type promoteReplicaArgs struct {
	projectArg
	ReplicaID string `json:"replica_id" jsonschema:"the read replica's project id, from the database's replica list"`
	confirmArg
}

func readReplicaTools() []entry {
	return []entry{
		tool("promote_read_replica", "Promote one read replica of the project's database to a standalone database of its own. "+
			"It is one way: the replica stops following its source, can no longer be a replica, gets its own credentials, and counts as a project of its own against the plan. "+
			"Writes to the source stop reaching it from then on. Admins only. The promotion runs in the background and can take minutes: this call answers with its state and a poll hint, "+
			"and get_read_replica_promotion reads it until it is done or failed."+confirmNote, writeTool, promoteReadReplica),
		tool("get_read_replica_promotion", "Where the promotion of one read replica stands: pending, running, done, or failed with a message. "+
			"Read-only: nothing is changed.", readTool, getReadReplicaPromotion),
	}
}

// replicaList is the answer of the replica list route: the replicas under one key.
type replicaList struct {
	Replicas []replicaListed `json:"replicas"`
}

// replicaListed is one replica as the list route shows it.
type replicaListed struct {
	ProjectID   string          `json:"projectId"`
	ProjectName string          `json:"projectName"`
	Status      string          `json:"status"`
	Lag         *replicaLagView `json:"lag"`
}

// replicaLagView is how far behind its source a running replica is.
type replicaLagView struct {
	Streaming bool       `json:"streaming"`
	Bytes     *int64     `json:"bytes,omitempty"`
	Seconds   *float64   `json:"seconds,omitempty"`
	State     string     `json:"state"`
	DataUntil *time.Time `json:"dataUntil"`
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
		tool: "promote_read_replica", target: confirmTarget{projectID, in.ReplicaID}, token: in.ConfirmationToken, needsAdmin: true,
		describe: func(ctx context.Context) (string, error) {
			var listed replicaList
			if err := c.get(ctx, provisionAPI+projectID+replicasPath, nil, &listed); err != nil {
				return "", err
			}
			for _, replica := range listed.Replicas {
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
	var promotion map[string]any
	if err := c.send(ctx, http.MethodPost, provisionAPI+projectID+replicasPath+replicaID+"/promote", nil, nil, &promotion); err != nil {
		return nil, err
	}
	return withPollHint(promotion), nil
}

// withPollHint adds how to follow the promotion to the answer, whatever the route sent.
func withPollHint(promotion map[string]any) map[string]any {
	if promotion == nil {
		promotion = map[string]any{}
	}
	promotion["poll"] = promotionPollHint
	return promotion
}

func getReadReplicaPromotion(ctx context.Context, c *call, in replicaPromotionArgs) (any, error) {
	projectID, err := c.useProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	replicaID, err := segment("replica_id", in.ReplicaID)
	if err != nil {
		return nil, err
	}
	var status map[string]any
	if err := c.get(ctx, provisionAPI+projectID+replicasPath+replicaID+"/promotion", nil, &status); err != nil {
		return nil, err
	}
	return status, nil
}

func describePromotion(replica replicaListed) string {
	return fmt.Sprintf("the read replica %q (%s, %s) becomes a standalone database and cannot be made a replica again: %s. It stops following its source and gets its own credentials, and counts as a project of its own against the plan",
		replica.ProjectName, replica.ProjectID, replica.Status, lagSentence(replica.Lag))
}

// lagSentence says how much of the source's writes the replica has, without claiming more than was measured: the
// distance is what it received and has not applied, so a replica that is not receiving has an unknown one.
func lagSentence(lag *replicaLagView) string {
	switch {
	case lag == nil:
		return "its lag could not be read, so how far behind it is, is unknown"
	case !lag.Streaming:
		return cutOffSentence(lag)
	case lag.Bytes == nil || lag.Seconds == nil:
		return "it is receiving from its source; how far behind it is, is unknown"
	case *lag.Bytes == 0:
		return "it has applied everything it received; writes still on their way from the source are not in it"
	default:
		return fmt.Sprintf("it is %d bytes and %.1f seconds behind what it received; writes the source took after that are lost to it", *lag.Bytes, *lag.Seconds)
	}
}

// cutOffSentence is lagSentence for a replica that receives nothing.
func cutOffSentence(lag *replicaLagView) string {
	until := ""
	if lag.DataUntil != nil {
		until = ", and the last change it has is from " + lag.DataUntil.UTC().Format(time.RFC3339)
	}
	state := domain.ReplicaState(lag.State)
	switch {
	case state == domain.ReplicaLost:
		return "it is not receiving from its source and can no longer catch up: writes the source took since it stopped are not in it" + until
	case state == domain.ReplicaNotReceiving && lag.Bytes != nil:
		return fmt.Sprintf("it is not receiving from its source right now: about %d bytes the source wrote are not in it%s", *lag.Bytes, until)
	default:
		return "it is not receiving from its source right now; the distance is unknown, and writes the source took since it stopped are not in it" + until
	}
}
