package k8s

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// AppWorkloadName is the name the app's copies carry. A rename reaches them only with the next deploy, and a deploy under
// a new name that failed can leave Deployments under two: then it is the one that runs, else the one a stop marked, and
// among equals the one under appName, then the newest. An app without a workload answers appName.
func (c *Client) AppWorkloadName(ctx context.Context, namespace, appID, appName string) (string, error) {
	list, err := c.clientset.AppsV1().Deployments(namespace).List(ctx, metav1.ListOptions{LabelSelector: appOwnedSelector(appID)})
	if err != nil {
		return "", fmt.Errorf(errListAppDeployments, err)
	}
	if len(list.Items) == 0 {
		return appName, nil
	}
	serving := slices.MaxFunc(list.Items, func(a, b appsv1.Deployment) int {
		return cmp.Or(
			cmp.Compare(copiesRank(&a), copiesRank(&b)),
			cmp.Compare(rankIf(a.Labels[AppLabelName] == appName), rankIf(b.Labels[AppLabelName] == appName)),
			a.CreationTimestamp.Compare(b.CreationTimestamp.Time),
		)
	})
	return serving.Labels[AppLabelName], nil
}

// copiesRank puts a Deployment that runs above one that a stop marked, and both above one that is down for good. A start
// leaves the mark on the ones it does not bring back, so the mark alone does not say what serves.
func copiesRank(dep *appsv1.Deployment) int {
	_, stopped := dep.Annotations[appPausedReplicasAnnotation]
	return 2*rankIf(replicasOf(dep) > 0) + rankIf(stopped)
}

func rankIf(yes bool) int {
	if yes {
		return 1
	}
	return 0
}
