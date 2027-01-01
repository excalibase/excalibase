//go:build live

package k8s

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1479: a command of an older claim reaches the real Kubernetes late. Needs a cluster with the CloudNativePG operator, a
// default storage class and the chart's tenant-role.yaml for the login provisioning-sa of the namespace PLATFORM_NAMESPACE.
// KUBECONFIG names an admin, who makes the namespaces; every step itself is done as that login, with its real rights and
// behind the chart's admission policies. Each test removes its namespace.
//
//	PLATFORM_NAMESPACE=excalibase-platform go test ./internal/k8s/ -tags=live -run 'TestALateReplaceDoesNothing|TestAnOlderJobsObjectIsReplaced|TestALateDeleteOfAProjectsNamespaceDoesNothing|TestAnHonestStepGetsThroughBesideABusyOperator' -v -count=1 -timeout 25m
const claimImage = "ghcr.io/cloudnative-pg/postgresql:17@sha256:9f9286957d1030e0b5964804b557c635603a296d26c6212372f9d416ebb6f168"

var (
	claimMaps   = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
	claimSpaces = schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}
	claimBinds  = schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "rolebindings"}
)

// claimClient is the product's own login; claimAdmin the one KUBECONFIG names.
func claimClient(t *testing.T, kubeconfig string) dynamic.Interface {
	t.Helper()
	platform := os.Getenv("PLATFORM_NAMESPACE")
	if platform == "" {
		t.Fatal("PLATFORM_NAMESPACE must name the namespace of the product's login")
	}
	return claimDynamic(t, kubeconfig, "system:serviceaccount:"+platform+":provisioning-sa")
}

func claimAdmin(t *testing.T) dynamic.Interface {
	t.Helper()
	return claimDynamic(t, os.Getenv("KUBECONFIG"), "")
}

func claimDynamic(t *testing.T, kubeconfig, as string) dynamic.Interface {
	t.Helper()
	cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		t.Fatalf("KUBECONFIG must name a cluster with the CloudNativePG operator: %v", err)
	}
	cfg.Impersonate.UserName = as
	client, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// claimSpace makes a project's namespace for the test, bound as every project's is, and removes it at the end; container is
// its container's id, "" in one from before there were containers. It is handed out when our login is let in there and the
// policy for namespaces is in force: it refuses a strange annotation. Its name is waited for and not its words, which are
// those of the first of its rules that says no.
func claimSpace(t *testing.T, container string) string {
	t.Helper()
	ctx, admin, name := context.Background(), claimAdmin(t), fmt.Sprintf("claim-number-%d", time.Now().UnixNano())
	labels := map[string]any{"excalibase.io/type": "project"}
	if container != "" {
		labels["excalibase.io/container"] = container
	}
	space := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": name, "labels": labels}}}
	if _, err := admin.Resource(claimSpaces).Create(ctx, space, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Resource(claimSpaces).Delete(ctx, name, metav1.DeleteOptions{}) })
	bind := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding",
		"metadata": map[string]any{"name": ProjectRoleBindingName},
		"roleRef":  map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": "excalibase-provisioning-project"},
		"subjects": []any{map[string]any{"kind": "ServiceAccount", "name": "provisioning-sa", "namespace": os.Getenv("PLATFORM_NAMESPACE")}}}}
	if _, err := admin.Resource(claimBinds).Namespace(name).Create(ctx, bind, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	ours := claimClient(t, os.Getenv("KUBECONFIG")).Resource(claimSpaces)
	claimUntil(t, "our login reads the namespace", func() bool {
		_, err := ours.Get(ctx, name, metav1.GetOptions{})
		return err == nil
	})
	claimUntil(t, "the policy refuses a strange annotation", func() bool {
		_, err := ours.Patch(ctx, name, types.MergePatchType, []byte(`{"metadata":{"annotations":{"probe":"1"}}}`), metav1.PatchOptions{DryRun: []string{metav1.DryRunAll}})
		return err != nil && strings.Contains(err.Error(), "ValidatingAdmissionPolicy 'excalibase-provisioning-namespace-container-label'")
	})
	return name
}

func claimDatabase() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "postgresql.cnpg.io/v1", "kind": "Cluster", "metadata": map[string]any{"name": "db"},
		"spec": map[string]any{"instances": int64(1), "imageName": claimImage, "storage": map[string]any{"size": "1Gi"},
			"resources": map[string]any{"requests": map[string]any{"cpu": "50m", "memory": "128Mi"}}}}}
}

func claimUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(6 * time.Minute); !ok(); time.Sleep(200 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("never happened: %s", what)
		}
	}
}

// claimMakes is the newer claim's step: it comes again until the old object is gone and its own one runs.
func claimMakes(t *testing.T, c Claimed) *unstructured.Unstructured {
	t.Helper()
	claimUntil(t, "the database is made", func() bool {
		done, err := c.Make(context.Background(), claimDatabase())
		if err != nil {
			t.Fatal(err)
		}
		return done
	})
	var live *unstructured.Unstructured
	claimUntil(t, "the database runs", func() (ready bool) {
		var err error
		live, err = c.API.Get(context.Background(), "db", metav1.GetOptions{})
		if err != nil {
			return false
		}
		n, _, _ := unstructured.NestedInt64(live.Object, "status", "readyInstances")
		return n == 1
	})
	return live
}

func claimSQL(t *testing.T, ns, q string) string {
	t.Helper()
	out, err := exec.Command("kubectl", "-n", ns, "exec", "db-1", "-c", "postgres", "--", "psql", "-tAqc", q).CombinedOutput()
	if err != nil {
		t.Fatalf("psql: %v %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// slowWay passes bytes on to Kubernetes, or keeps what was sent and hands it over later, as a slow network does.
type slowWay struct {
	mu   sync.Mutex
	turn *sync.Cond
	hold bool
	kept int
}

func (w *slowWay) keep(hold bool) {
	w.mu.Lock()
	w.hold = hold
	w.turn.Broadcast()
	w.mu.Unlock()
}

func (w *slowWay) has() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.kept
}

func (w *slowWay) pass(in, out net.Conn) {
	b := make([]byte, 64<<10)
	for {
		n, err := in.Read(b)
		w.mu.Lock()
		if w.hold {
			w.kept += n
		}
		for w.hold {
			w.turn.Wait()
		}
		w.mu.Unlock()
		if n > 0 {
			_, _ = out.Write(b[:n])
		}
		if err != nil {
			return
		}
	}
}

func newSlowWay(t *testing.T) (*slowWay, dynamic.Interface) {
	t.Helper()
	cfg, err := clientcmd.LoadFromFile(os.Getenv("KUBECONFIG"))
	if err != nil {
		t.Fatal(err)
	}
	w := &slowWay{}
	w.turn = sync.NewCond(&w.mu)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	var target string
	for _, c := range cfg.Clusters {
		host := strings.TrimPrefix(c.Server, "https://")
		target = strings.Replace(host, "0.0.0.0", "127.0.0.1", 1)
		c.Server, c.TLSServerName = "https://"+l.Addr().String(), strings.Split(target, ":")[0]
	}
	file := filepath.Join(t.TempDir(), "kube")
	if err := clientcmd.WriteToFile(*cfg, file); err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", target)
			if err != nil {
				_ = in.Close()
				continue
			}
			go func() { _, _ = io.Copy(in, out); _ = in.Close() }()
			go w.pass(in, out)
		}
	}()
	return w, claimClient(t, file)
}

// "Replace the database" stops in the middle, another server takes over and finishes, then the late command comes. Once the
// late server wakes up again, once its DELETE was on the way to Kubernetes all the time. By name alone, as a call without a
// number does it, the new database is lost: otherwise the test would prove nothing.
func TestALateReplaceDoesNothing(t *testing.T) {
	for how, late := range map[string]func(*replaced) error{
		"stood still": (*replaced).lateAfterAPause,
		"on the way":  func(r *replaced) error { return lateDelete(r.t, r.ns, true, r.replace) },
	} {
		t.Run(how, func(t *testing.T) {
			r := newReplaced(t)
			err := late(r)
			if same, getErr := r.untouched(); !same || !errors.Is(err, storage.ErrOldNumber) {
				t.Fatalf("the late command: %v; the new database is untouched: %v (%v)", err, same, getErr)
			}
			if got := claimSQL(t, r.ns, "SELECT v FROM kept"); got != "written after the restore" {
				t.Errorf("the row is %q", got)
			}
		})
	}
	t.Run("on the way without a number", func(t *testing.T) {
		r := newReplaced(t)
		_ = lateDelete(t, r.ns, false, r.replace)
		if same, _ := r.untouched(); same {
			t.Error("the new database stayed even without the number")
		}
	})
}

// replaced is a database that a newer claim replaces while an older one's command is late.
type replaced struct {
	t    *testing.T
	ns   string
	api  dynamic.ResourceInterface
	made *unstructured.Unstructured
}

func newReplaced(t *testing.T) *replaced {
	t.Helper()
	client := claimClient(t, os.Getenv("KUBECONFIG"))
	r := &replaced{t: t, ns: claimSpace(t, "")}
	r.api = client.Resource(CNPGClusterGVR).Namespace(r.ns)
	claimMakes(t, Claimed{API: r.api, Number: 1, Mark: "before"})
	return r
}

// replace is the newer claim's whole work, and the customer's first row in the new database.
func (r *replaced) replace() {
	newer := Claimed{API: r.api, Number: 9, Mark: "new"}
	if err := newer.Remove(context.Background(), "db"); err != nil {
		r.t.Error(err)
	}
	r.made = claimMakes(r.t, newer)
	claimSQL(r.t, r.ns, "CREATE TABLE kept (v text); INSERT INTO kept VALUES ('written after the restore')")
}

// lateAfterAPause is the older claim's remove by a server that stands still just before its command.
func (r *replaced) lateAfterAPause() error {
	pause := sync.OnceFunc(r.replace)
	return (Claimed{API: r.api, Number: 5, Mark: "new", Before: func(what string) {
		if what == "remove" {
			pause()
		}
	}}).Remove(context.Background(), "db")
}

func (r *replaced) untouched() (bool, error) {
	now, err := r.api.Get(context.Background(), "db", metav1.GetOptions{})
	return err == nil && now.GetUID() == r.made.GetUID() && now.GetDeletionTimestamp() == nil, err
}

// lateDelete sends the older claim's delete on a way that holds it until replace is done.
func lateDelete(t *testing.T, ns string, withNumber bool, replace func()) error {
	t.Helper()
	// A whole new database is made meanwhile, and the client would give up a connection that is silent for so long.
	t.Setenv("HTTP2_READ_IDLE_TIMEOUT_SECONDS", "0")
	way, client := newSlowWay(t)
	api := client.Resource(CNPGClusterGVR).Namespace(ns)
	ended, held := make(chan error, 1), false
	go func() {
		if !withNumber {
			_, _ = api.Get(context.Background(), "db", metav1.GetOptions{}) // the connection is open: what is held is the delete
			way.keep(true)
			ended <- api.Delete(context.Background(), "db", metav1.DeleteOptions{})
			return
		}
		ended <- (Claimed{API: api, Number: 5, Mark: "new", Before: func(what string) {
			if what == "remove" && !held {
				held = true
				way.keep(true)
			}
		}}).Remove(context.Background(), "db")
	}()
	claimUntil(t, "the delete is on the way", func() bool { return way.has() > 0 })
	replace()
	way.keep(false)
	return <-ended
}

// A late create of an older job in the gap.
func TestAnOlderJobsObjectIsReplaced(t *testing.T) {
	ctx, client := context.Background(), claimClient(t, os.Getenv("KUBECONFIG"))
	api := client.Resource(claimMaps).Namespace(claimSpace(t, ""))
	older, newer := Claimed{API: api, Number: 5, Mark: "one"}, Claimed{API: api, Number: 9, Mark: "two"}
	if ok, err := older.Make(ctx, claimObject("db")); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := newer.Make(ctx, claimObject("db")); ok || err != nil {
		t.Fatalf("the older job's object was taken for the new one: %v %v", ok, err)
	}
	if ok, err := newer.Make(ctx, claimObject("db")); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if err := older.Remove(ctx, "db"); !errors.Is(err, storage.ErrOldNumber) {
		t.Fatalf("the older job removed it: %v", err)
	}
}

// A project's namespace: a late delete must not take the project made again under it, and the right one removes it.
func TestALateDeleteOfAProjectsNamespaceDoesNothing(t *testing.T) {
	for what, container := range map[string]string{"with a container": "prj-aaaaaaaaaaaa", "from before containers": ""} {
		t.Run(what, func(t *testing.T) { lateDeleteOfANamespace(t, claimSpace(t, container)) })
	}
}

func lateDeleteOfANamespace(t *testing.T, ns string) {
	t.Helper()
	ctx := context.Background()
	spaces := claimClient(t, os.Getenv("KUBECONFIG")).Resource(claimSpaces)
	late := Claimed{API: spaces, Number: 5, Before: func(what string) {
		if what == "remove" {
			if _, err := (Claimed{API: spaces, Number: 9}).Change(ctx, ns, nil); err != nil {
				t.Error(err)
			}
		}
	}}
	if err := late.Remove(ctx, ns); !errors.Is(err, storage.ErrOldNumber) {
		t.Fatalf("the late delete of the namespace: %v", err)
	}
	if space, err := spaces.Get(ctx, ns, metav1.GetOptions{}); err != nil || space.GetDeletionTimestamp() != nil {
		t.Errorf("the namespace is going: %v", err)
	}
	if err := (Claimed{API: spaces, Number: 9}).Remove(ctx, ns); err != nil {
		t.Errorf("the newer one's own delete of the namespace: %v", err)
	}
	if space, err := spaces.Get(ctx, ns, metav1.GetOptions{}); err == nil && space.GetDeletionTimestamp() == nil {
		t.Error("the namespace stayed")
	}
}

// Somebody writes to the object all the time, as the operator does; a remove with the right number still gets through.
func TestAnHonestStepGetsThroughBesideABusyOperator(t *testing.T) {
	client := claimClient(t, os.Getenv("KUBECONFIG"))
	api := client.Resource(claimMaps).Namespace(claimSpace(t, ""))
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	if ok, err := (Claimed{API: api, Number: 1, Mark: "m"}).Make(ctx, claimObject("db")); !ok || err != nil {
		t.Fatal(ok, err)
	}
	wrote := make(chan struct{})
	go keepsWriting(ctx, api, sync.OnceFunc(func() { close(wrote) }))
	<-wrote
	if err := (Claimed{API: api, Number: 2, Mark: "m"}).Remove(ctx, "db"); err != nil {
		t.Fatal(err)
	}
}

// keepsWriting changes the object again and again until ctx ends, and says each time that it did.
func keepsWriting(ctx context.Context, api dynamic.ResourceInterface, wrote func()) {
	for i := 0; ctx.Err() == nil; i++ {
		if o, err := api.Get(ctx, "db", metav1.GetOptions{}); err == nil {
			_ = unstructured.SetNestedField(o.Object, fmt.Sprint(i), "data", "n")
			if _, err := api.Update(ctx, o, metav1.UpdateOptions{}); err == nil {
				wrote()
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
}
