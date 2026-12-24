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
	// Building is a database whose cluster may not be written yet.
	Building bool
	// NewBytes is the volume a database with no claim yet is made with, room above Bytes included
	// (EXC-1260); zero is Bytes. Further copies are made as large as the claims there are.
	NewBytes int64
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
	pattern *regexp.Regexp, claims []corev1.PersistentVolumeClaim, count recordedDisks) error {
	groups := sizedGroups(nodes, pattern)
	classes := classGroups{}
	placed, err := c.claimsInGroups(ctx, groups, claims, classes)
	if err != nil {
		return err
	}
	committed := map[string]int64{}
	for _, claim := range placed {
		committed[claim.Annotations[selectedNodeAnnotation]] += claimBytes(claim)
	}
	if err := c.addAskedDisks(ctx, committedRoom{committed, groups, classes, count}, claims, placed); err != nil {
		return err
	}
	for node, held := range groups {
		if left := held.size - committed[node]; left < room[node] {
			room[node] = max(0, left)
		}
	}
	return nil
}

// committedRoom is what is asked for on each server, as one room read builds it up.
type committedRoom struct {
	bytes   map[string]int64
	groups  map[string]nodeGroups
	classes classGroups
	count   recordedDisks
}

// addAskedDisks adds what the record asks for beyond the claims: the growth of a claim not yet patched, and
// the copies that have no volume yet. Where a database's volumes are, and of what class, its claims say; the
// row's class serves only while there is no claim.
func (c *Client) addAskedDisks(ctx context.Context, room committedRoom, claims []corev1.PersistentVolumeClaim,
	inGroups []*corev1.PersistentVolumeClaim) error {
	if c.askedDisks == nil {
		return nil
	}
	asked, err := c.askedDisks(ctx)
	if err != nil {
		return fmt.Errorf("read the recorded database disks: %w", err)
	}
	held := placedByCluster(claims)
	if room.count == writtenOnly {
		if asked, err = c.writtenDisks(ctx, asked, held); err != nil {
			return err
		}
	}
	for _, disk := range asked {
		for _, claim := range held[disk.Namespace+"/"+disk.Cluster] {
			if slices.Contains(inGroups, claim) {
				room.bytes[claim.Annotations[selectedNodeAnnotation]] += max(0, disk.Bytes-claimBytes(claim))
			}
		}
	}
	return c.placeAllMissingCopies(ctx, room, held, asked)
}

// placedByCluster is every database's claims that have a server, whatever their class.
func placedByCluster(claims []corev1.PersistentVolumeClaim) map[string][]*corev1.PersistentVolumeClaim {
	held := map[string][]*corev1.PersistentVolumeClaim{}
	for i := range claims {
		claim := &claims[i]
		if cluster := claimCluster(claim); cluster != "" && claim.Annotations[selectedNodeAnnotation] != "" {
			key := claim.Namespace + "/" + cluster
			held[key] = append(held[key], claim)
		}
	}
	return held
}

// placeAllMissingCopies takes each copy with no volume yet off a server that can take a database and holds
// none of this one's: the one with the most room, which is where the scheduler can put it. Which server it
// will be is not yet known.
func (c *Client) placeAllMissingCopies(ctx context.Context, room committedRoom,
	held map[string][]*corev1.PersistentVolumeClaim, asked []AskedDisk) error {
	var usable map[string]bool
	for _, disk := range asked {
		claims := held[disk.Namespace+"/"+disk.Cluster]
		if disk.Copies <= len(claims) {
			continue
		}
		if len(claims) > 0 && claims[0].Spec.StorageClassName != nil {
			disk.Class = *claims[0].Spec.StorageClassName
		}
		pattern, err := c.cachedClassGroups(ctx, room.classes, disk.Class)
		if err != nil {
			return err
		}
		if pattern == nil {
			continue
		}
		if usable == nil {
			if usable, err = c.serversForDatabases(ctx); err != nil {
				return err
			}
		}
		placeMissingCopies(room, usable, pattern, claims, disk)
	}
	return nil
}

func placeMissingCopies(room committedRoom, usable map[string]bool, pattern *regexp.Regexp,
	claims []*corev1.PersistentVolumeClaim, disk AskedDisk) {
	taken := map[string]bool{}
	for _, claim := range claims {
		taken[claim.Annotations[selectedNodeAnnotation]] = true
	}
	size := max(disk.Bytes, disk.NewBytes)
	if len(claims) > 0 {
		size = max(disk.Bytes, claimBytes(claims[0]))
	}
	for copies := disk.Copies - len(claims); copies > 0; copies-- {
		node := roomiestServer(room, usable, pattern, taken)
		if node == "" {
			return
		}
		taken[node] = true
		room.bytes[node] += size
	}
}

// serversForDatabases is the servers a database can be put on: not drained, not tainted, as admission reads them.
func (c *Client) serversForDatabases(ctx context.Context) (map[string]bool, error) {
	var capacity ClusterCapacity
	if err := c.accumulateNodeCapacity(ctx, &capacity); err != nil {
		return nil, err
	}
	usable := map[string]bool{}
	for _, node := range capacity.Nodes {
		usable[node.Name] = !node.Tainted
	}
	return usable, nil
}

func roomiestServer(room committedRoom, usable map[string]bool, pattern *regexp.Regexp, taken map[string]bool) string {
	best, most := "", int64(0)
	for node, held := range room.groups {
		if taken[node] || !usable[node] || !slices.ContainsFunc(held.names, pattern.MatchString) {
			continue
		}
		if left := held.size - room.bytes[node]; best == "" || left > most || (left == most && node < best) {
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
	claims []corev1.PersistentVolumeClaim, classes classGroups) ([]*corev1.PersistentVolumeClaim, error) {
	var placed []*corev1.PersistentVolumeClaim
	for i := range claims {
		claim := &claims[i]
		held, known := groups[claim.Annotations[selectedNodeAnnotation]]
		if !known || claim.Spec.StorageClassName == nil {
			continue
		}
		pattern, err := c.cachedClassGroups(ctx, classes, *claim.Spec.StorageClassName)
		if err != nil {
			return nil, err
		}
		if pattern != nil && slices.ContainsFunc(held.names, pattern.MatchString) {
			placed = append(placed, claim)
		}
	}
	return placed, nil
}

// classGroups holds what each class cuts from, so that one room read asks for a class once.
type classGroups map[string]*regexp.Regexp

func (c *Client) cachedClassGroups(ctx context.Context, classes classGroups, name string) (*regexp.Regexp, error) {
	pattern, read := classes[name]
	if read {
		return pattern, nil
	}
	pattern, err := c.lvmClassGroups(ctx, name)
	if err != nil {
		return nil, err
	}
	classes[name] = pattern
	return pattern, nil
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
