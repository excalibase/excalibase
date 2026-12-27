package docbrowser

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// A write Postgres refuses as read-only (25006) leaves gateway 0.117.0 as a time limit (50) spent waiting
// for a new primary. Why the database is read-only is only in the platform's record of its own hold.
const (
	gatewayTimeLimit    = 50
	gatewayReadOnlyText = "waiting for a new primary"
)

var (
	ErrReadOnly = errors.New("The database is not taking changes right now.") //nolint:staticcheck // shown to the user as written
	// The two holds are said in the words of the disk alert and its banner.
	ErrDiskFull     = errors.New("The database is read-only because its disk is nearly full. Reading data and signing in to your app still work, and you can delete documents and drop collections; adding and changing data is refused. Drop a collection you no longer need to free space, make the disk larger on a paid plan, up to the largest it allows, or move the database to a plan with a bigger disk.") //nolint:staticcheck // shown to the user as written
	ErrDiskFullOurs = errors.New("The database is read-only because files of ours, not your data, filled its disk. This is a problem on our side and we are working on it. Your data is safe; you do not need to delete anything.")                                                                                                                                                                                 //nolint:staticcheck // shown to the user as written
)

// HoldReader says whether the platform holds the project's database read-only, and whether files of ours
// filled its disk.
type HoldReader func(ctx context.Context, projectID string) (held, uploads bool, err error)

// ClusterReader reads a project's cluster, which carries the platform's record of its hold.
type ClusterReader interface {
	GetCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error)
}

// ClusterHold reads the hold the disk guard noted on the project's cluster.
func ClusterHold(projects ProjectFinder, clusters ClusterReader) HoldReader {
	return func(ctx context.Context, projectID string) (bool, bool, error) {
		inst, err := projects.FindByProjectID(projectID)
		if err != nil || inst == nil || inst.DeploymentMode != domain.ModeK8s {
			return false, false, err
		}
		cluster, err := clusters.GetCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, inst.Infra.PostgresCluster())
		if err != nil {
			return false, false, fmt.Errorf("read the cluster of %s: %w", projectID, err)
		}
		state, held := k8s.ReadDiskReadOnly(cluster)
		return held, state.Uploads, nil
	}
}

func refusedAsReadOnly(err error) bool {
	var serverErr mongo.ServerError
	return errors.As(err, &serverErr) && serverErr.HasErrorCode(gatewayTimeLimit) &&
		strings.Contains(rawServerMessage(err), gatewayReadOnlyText)
}

// whyReadOnly names the platform's hold when it is on record; otherwise the refusal is left as it is.
func (s *Service) whyReadOnly(ctx context.Context, projectID string, refusal error) error {
	if s.hold == nil {
		return refusal
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	held, uploads, err := s.hold(ctx, projectID)
	switch {
	case err != nil:
		log.Printf("document browser: the disk hold could not be read: %v", err)
		return refusal
	case !held:
		return refusal
	case uploads:
		return fmt.Errorf(causedBy, ErrDiskFullOurs, refusal)
	}
	return fmt.Errorf(causedBy, ErrDiskFull, refusal)
}
