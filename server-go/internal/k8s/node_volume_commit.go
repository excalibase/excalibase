package k8s

import (
	"context"
	"fmt"
	"log"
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

// volumeRoomSettings is what the room check needs to know of this install.
type volumeRoomSettings struct {
	volumeRoomNamespace string // where the LVM driver reports each server's volume room; empty checks nothing per server
	askedDisks          AskedDisks
}

// AskedDisk is what the platform's own record says one database asks for: the disk of each of its copies,
// written before the cluster is, and the copies it should have when volumes may still be missing for them.
type AskedDisk struct {
	// Namespace and Cluster name the database's claims, Cluster as AskedCluster gives it.
	Namespace, Cluster string
	// Class is the storage class its volumes are cut on.
	Class  string
	Bytes  int64
	Copies int
}

// AskedDisks reads the platform's record of every database in one call, so the cost of a room read does not
// grow with the number of projects and no unreadable cluster can refuse a change elsewhere.
type AskedDisks func(context.Context) ([]AskedDisk, error)

// SetAskedDisks gives the client the platform's record; without it only the claims are counted.
func (c *Client) SetAskedDisks(source AskedDisks) { c.askedDisks = source }

// AskedCluster keys a database's cluster the way its claims are keyed.
func AskedCluster(postgresCluster, mysqlCluster string, mysql bool) string {
	if mysql {
		return "mysql/" + mysqlCluster
	}
	return postgresCluster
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
	if err := c.addAskedDisks(ctx, committed, groups, placed); err != nil {
		return err
	}
	for node, held := range groups {
		if left := held.size - committed[node]; left < room[node] {
			room[node] = max(0, left)
		}
	}
	return nil
}

// addAskedDisks adds what the record asks for beyond the claims: the growth of a claim not yet patched, and
// the copies that have no volume yet.
func (c *Client) addAskedDisks(ctx context.Context, committed map[string]int64, groups map[string]nodeGroups,
	placed []*corev1.PersistentVolumeClaim) error {
	if c.askedDisks == nil {
		return nil
	}
	asked, err := c.askedDisks(ctx)
	if err != nil {
		return fmt.Errorf("read the recorded database disks: %w", err)
	}
	held := map[string][]*corev1.PersistentVolumeClaim{}
	for _, claim := range placed {
		if cluster := claimCluster(claim); cluster != "" {
			key := claim.Namespace + "/" + cluster
			held[key] = append(held[key], claim)
		}
	}
	var missing []AskedDisk
	for _, disk := range asked {
		claims := held[disk.Namespace+"/"+disk.Cluster]
		for _, claim := range claims {
			committed[claim.Annotations[selectedNodeAnnotation]] += max(0, disk.Bytes-claimBytes(claim))
		}
		if disk.Copies > len(claims) {
			missing = append(missing, disk)
		}
	}
	for _, disk := range missing {
		if err := c.placeMissingCopies(ctx, committed, groups, held[disk.Namespace+"/"+disk.Cluster], disk); err != nil {
			return err
		}
	}
	return nil
}

// placeMissingCopies takes each copy with no volume yet off a server that holds none of this database's: the
// one with the most room, which is where the scheduler can put it. Which server it will be is not yet known.
func (c *Client) placeMissingCopies(ctx context.Context, committed map[string]int64, groups map[string]nodeGroups,
	claims []*corev1.PersistentVolumeClaim, disk AskedDisk) error {
	pattern, err := c.lvmClassGroups(ctx, disk.Class)
	if err != nil || pattern == nil {
		return err
	}
	taken := map[string]bool{}
	for _, claim := range claims {
		taken[claim.Annotations[selectedNodeAnnotation]] = true
	}
	for copies := disk.Copies - len(claims); copies > 0; copies-- {
		node := roomiestServer(committed, groups, pattern, taken)
		if node == "" {
			return nil
		}
		taken[node] = true
		committed[node] += disk.Bytes
	}
	return nil
}

func roomiestServer(committed map[string]int64, groups map[string]nodeGroups, pattern *regexp.Regexp, taken map[string]bool) string {
	best, most := "", int64(0)
	for node, held := range groups {
		if taken[node] || !slices.ContainsFunc(held.names, pattern.MatchString) {
			continue
		}
		if left := held.size - committed[node]; best == "" || left > most || (left == most && node < best) {
			best, most = node, left
		}
	}
	return best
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
			if !pattern.MatchString(name) {
				continue
			}
			size, err := quantityBytes(group["size"])
			if err != nil {
				log.Printf("WARN: server %s reports no size for volume group %s: its room is not checked against what is asked for", nodes[i].GetName(), name)
				continue
			}
			held.names = append(held.names, name)
			held.size += size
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
