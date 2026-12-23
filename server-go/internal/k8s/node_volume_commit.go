package k8s

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// The driver reports a server's free space some time after it changes, so a volume just made or grown still
// reads as room (EXC-1191). What has been asked for on a server is known at once: every claim placed there,
// and the disk a database cluster asks for before its operator has patched the claim. A server never has more
// room than its volume groups less that.

const lvmVolumeGroupsField = "volumeGroups"

// nodeGroups is a server's volume groups the class cuts from: their names and their size together.
type nodeGroups struct {
	names []string
	size  int64
}

// boundByCommitted lowers each server's room to what its volume groups hold less what is asked for there.
func (c *Client) boundByCommitted(ctx context.Context, room map[string]int64, nodes []unstructured.Unstructured,
	pattern *regexp.Regexp, claims []corev1.PersistentVolumeClaim) error {
	groups := sizedGroups(nodes, pattern)
	placed, err := c.claimsInGroups(ctx, groups, claims)
	if err != nil {
		return err
	}
	committed := map[string]int64{}
	for _, claim := range placed {
		committed[claim.Annotations[selectedNodeAnnotation]] += claimBytes(claim)
	}
	if err := c.addUnclaimedGrowth(ctx, committed, placed); err != nil {
		return err
	}
	for node, held := range groups {
		if left := held.size - committed[node]; left < room[node] {
			room[node] = max(0, left)
		}
	}
	return nil
}

// sizedGroups reads the matching groups of every server that reports their size.
func sizedGroups(nodes []unstructured.Unstructured, pattern *regexp.Regexp) map[string]nodeGroups {
	sized := map[string]nodeGroups{}
	for i := range nodes {
		reported, _, _ := unstructured.NestedSlice(nodes[i].Object, lvmVolumeGroupsField)
		var held nodeGroups
		for _, raw := range reported {
			group, _ := raw.(map[string]interface{})
			name, _ := group["name"].(string)
			if size, err := quantityBytes(group["size"]); err == nil && pattern.MatchString(name) {
				held.names = append(held.names, name)
				held.size += size
			}
		}
		if len(held.names) > 0 {
			sized[nodes[i].GetName()] = held
		}
	}
	return sized
}

// claimsInGroups is the claims whose volume is, or will be, in one of a server's groups.
func (c *Client) claimsInGroups(ctx context.Context, groups map[string]nodeGroups,
	claims []corev1.PersistentVolumeClaim) ([]*corev1.PersistentVolumeClaim, error) {
	patterns := map[string]*regexp.Regexp{}
	var placed []*corev1.PersistentVolumeClaim
	for i := range claims {
		claim := &claims[i]
		held, known := groups[claim.Annotations[selectedNodeAnnotation]]
		if !known || claim.Spec.StorageClassName == nil {
			continue
		}
		name := *claim.Spec.StorageClassName
		if _, read := patterns[name]; !read {
			pattern, err := c.lvmClassGroups(ctx, name)
			if err != nil {
				return nil, err
			}
			patterns[name] = pattern
		}
		if pattern := patterns[name]; pattern != nil && slices.ContainsFunc(held.names, pattern.MatchString) {
			placed = append(placed, claim)
		}
	}
	return placed, nil
}

// lvmClassGroups is the volume groups a class cuts from, nil for a class of another driver or one that is gone.
func (c *Client) lvmClassGroups(ctx context.Context, name string) (*regexp.Regexp, error) {
	class, err := c.clientset.StorageV1().StorageClasses().Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read StorageClass %q: %v", name, err)
	}
	if class.Provisioner != lvmProvisioner {
		return nil, nil
	}
	return classVolumeGroups(class.Parameters)
}

// addUnclaimedGrowth adds, on the server of each database claim, what its cluster asks for beyond the claim.
func (c *Client) addUnclaimedGrowth(ctx context.Context, committed map[string]int64, placed []*corev1.PersistentVolumeClaim) error {
	projects, err := c.clientset.CoreV1().Namespaces().List(ctx, metav1.ListOptions{LabelSelector: projectNamespaceSelector})
	if err != nil {
		return errListingProjectNamespaces(err)
	}
	for _, ns := range projects.Items {
		// A terminating namespace takes no new disk, and its clusters may be unreadable.
		if ns.DeletionTimestamp != nil {
			continue
		}
		asked, err := c.clusterDisks(ctx, ns.Name)
		if err != nil {
			return err
		}
		for _, claim := range placed {
			if claim.Namespace != ns.Name {
				continue
			}
			if want := asked[claimCluster(claim)]; want > claimBytes(claim) {
				committed[claim.Annotations[selectedNodeAnnotation]] += want - claimBytes(claim)
			}
		}
	}
	return nil
}

// claimCluster keys the database cluster a claim is a data disk of, "" for any other claim.
func claimCluster(claim *corev1.PersistentVolumeClaim) string {
	if name := claim.Labels[cnpgClusterLabel]; name != "" {
		return name
	}
	if claim.Labels[mocoCreatedByLabel] == "moco" && strings.HasPrefix(claim.Name, mysqlDataClaim+"-") {
		return "mysql/" + claim.Labels[mocoInstanceLabel]
	}
	return ""
}

// clusterDisks is the disk one copy of each database cluster in the namespace asks for, keyed as claimCluster.
func (c *Client) clusterDisks(ctx context.Context, namespace string) (map[string]int64, error) {
	disks := map[string]int64{}
	clusters, err := c.dynamicClient.Resource(CNPGClusterGVR).Namespace(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list database clusters in %s: %w", namespace, err)
	}
	for i := range clusters.Items {
		disk, err := ClusterStorageSize(&clusters.Items[i])
		if err != nil {
			return nil, err
		}
		disks[clusters.Items[i].GetName()] = disk.Value()
	}
	if !c.mysql {
		return disks, nil
	}
	mysqlClusters, err := c.dynamicClient.Resource(MOCOClusterGVR).Namespace(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list MySQL clusters in %s: %w", namespace, err)
	}
	for i := range mysqlClusters.Items {
		disk, err := MySQLClusterDisk(&mysqlClusters.Items[i])
		if err != nil {
			return nil, err
		}
		disks["mysql/"+mysqlClusters.Items[i].GetName()] = disk.Value()
	}
	return disks, nil
}
