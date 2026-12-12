package k8s

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"
	"sigs.k8s.io/yaml"
)

// recordWrites keeps every object the client creates, updates or deletes, in call order.
func recordWrites(t *testing.T, c *Client) func() string {
	t.Helper()
	var mu sync.Mutex
	var writes []string
	c.clientset.(interface {
		PrependReactor(verb, resource string, reaction k8stesting.ReactionFunc)
	}).PrependReactor("*", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
		verb := action.GetVerb()
		if verb == "get" || verb == "list" || verb == "watch" || action.GetResource().Resource == "selfsubjectaccessreviews" {
			return false, nil, nil
		}
		entry := fmt.Sprintf("%s %s/%s", verb, action.GetNamespace(), action.GetResource().Resource)
		if write, ok := action.(interface{ GetObject() runtime.Object }); ok {
			encoded, err := yaml.Marshal(write.GetObject())
			if err != nil {
				t.Errorf("encode %s: %v", entry, err)
			}
			entry += "\n" + string(encoded)
		} else if named, ok := action.(interface{ GetName() string }); ok {
			entry += " " + named.GetName() + "\n"
		}
		mu.Lock()
		writes = append(writes, entry)
		mu.Unlock()
		return false, nil, nil
	})
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		sorted := append([]string(nil), writes...)
		sort.Strings(sorted)
		return "---\n" + strings.Join(sorted, "---\n")
	}
}

// With sshbastion off nothing a project namespace gets changes: the same
// objects, byte for byte, from namespace creation and from the boot backfill.
// The golden was recorded before the bastion's ingress existed.
func TestSSHBastionOff_ProjectNamespacesGetExactlyWhatTheyGotBefore(t *testing.T) {
	t.Setenv("POD_NAMESPACE", "excalibase-platform")
	c, clientset, _ := newAccessClient(t, 1)
	written := recordWrites(t, c)
	ctx := context.Background()
	if err := c.CreateProjectNamespace(ctx, "org1-proj", "org1"); err != nil {
		t.Fatal(err)
	}
	if err := c.CreateContainerNamespace(ctx, "org1-apps", "org1", testContainerID); err != nil {
		t.Fatal(err)
	}
	if err := c.CreateDatabaseNamespace(ctx, "org1-db", "org1", testContainerID); err != nil {
		t.Fatal(err)
	}
	seedProjectNamespaces(t, clientset, 2)
	if _, err := c.BackfillProjectAccess(ctx); err != nil {
		t.Fatal(err)
	}
	if remaining := c.RetryProjectAccess(ctx, []string{"org-proj-000"}, quickBackoff); len(remaining) != 0 {
		t.Fatal(remaining)
	}
	assertGoldenAt(t, "testdata/namespace_policies/ssh-bastion-off-writes.yaml", written())
}
