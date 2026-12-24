package k8s

import (
	"context"
	"fmt"
	"strconv"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// replicaSetRevision is the number the Deployment controller gives each version of a pod template. A rollback
// renumbers the ReplicaSet it returns to, so the latest is always the highest.
const replicaSetRevision = "deployment.kubernetes.io/revision"

// OwnRelease is which release the pod belongs to: its ReplicaSet's revision within its Deployment. Nothing of
// it is in the pod's spec, so an upgrade that changes nothing restarts nothing (EXC-1290). The zero value
// stands for a pod no Deployment made.
func (c *Client) OwnRelease(ctx context.Context, namespace, pod string) (ReleaseStamp, error) {
	own, err := c.clientset.CoreV1().Pods(namespace).Get(ctx, pod, metav1.GetOptions{})
	if err != nil {
		return ReleaseStamp{}, fmt.Errorf("read the pod %s: %w", pod, err)
	}
	owner := metav1.GetControllerOf(own)
	if owner == nil || owner.Kind != "ReplicaSet" {
		return ReleaseStamp{}, nil
	}
	set, err := c.clientset.AppsV1().ReplicaSets(namespace).Get(ctx, owner.Name, metav1.GetOptions{})
	if err != nil {
		return ReleaseStamp{}, fmt.Errorf("read the replica set %s: %w", owner.Name, err)
	}
	deployment := metav1.GetControllerOf(set)
	revision, err := strconv.Atoi(set.Annotations[replicaSetRevision])
	if deployment == nil || err != nil || revision < 1 {
		return ReleaseStamp{}, nil
	}
	return ReleaseStamp{Install: string(deployment.UID), Revision: revision}, nil
}
