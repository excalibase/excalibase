package netmeter

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"strings"
	"testing"
)

type fakeFunctionPods struct {
	pods []FunctionPod
	err  error
}

func (f fakeFunctionPods) FunctionPods(context.Context) ([]FunctionPod, error) { return f.pods, f.err }

func projectsByNamespace(m map[string]string) NamespaceProjects {
	return func(context.Context) (map[string]string, error) { return m, nil }
}

func TestFunctionRuntimesAreMeteredAsTheirProjectsFunctionsApp(t *testing.T) {
	base := fakeCluster{pods: []AppPod{{UID: "app-pod", ProjectID: "p1", AppID: "web", NodeName: "n1"}}}
	functions := fakeFunctionPods{pods: []FunctionPod{{UID: "fn-pod", Namespace: "ns-1", NodeName: "n1"}}}
	cluster := WithFunctionRuntimes(base, functions, projectsByNamespace(map[string]string{"ns-1": "p1"}))
	pods, err := cluster.AppPods(context.Background())
	if err != nil || len(pods) != 2 {
		t.Fatalf("pods %+v err %v", pods, err)
	}
	got := pods[1]
	if got.UID != "fn-pod" || got.ProjectID != "p1" || got.AppID != FunctionsAppID || got.NodeName != "n1" {
		t.Errorf("function pod %+v", got)
	}
}

func TestAFunctionRuntimeInAnUnknownNamespaceIsNotAttributed(t *testing.T) {
	functions := fakeFunctionPods{pods: []FunctionPod{{UID: "fn-pod", Namespace: "stranger"}}}
	cluster := WithFunctionRuntimes(fakeCluster{}, functions, projectsByNamespace(map[string]string{"ns-1": "p1"}))
	pods, err := cluster.AppPods(context.Background())
	if err != nil || len(pods) != 0 {
		t.Fatalf("a pod that names no project cannot be attributed: %+v %v", pods, err)
	}
}

func TestAnUnattributedFunctionRuntimeIsSaidNotSilentlyDropped(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	functions := fakeFunctionPods{pods: []FunctionPod{{UID: "fn-pod", Namespace: "stranger"}}}
	cluster := WithFunctionRuntimes(fakeCluster{}, functions, projectsByNamespace(map[string]string{"ns-1": "p1"}))
	if _, err := cluster.AppPods(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logged.String(), "stranger") || !strings.Contains(logged.String(), "fn-pod") {
		t.Errorf("an unmetered runtime must be named in the log: %q", logged.String())
	}
}

func TestFunctionPodsThatCannotBeReadDoNotHideTheAppPods(t *testing.T) {
	base := fakeCluster{pods: []AppPod{{UID: "app-pod", ProjectID: "p1", AppID: "web"}}}
	cluster := WithFunctionRuntimes(base, fakeFunctionPods{err: errors.New("api down")}, projectsByNamespace(nil))
	pods, err := cluster.AppPods(context.Background())
	if err != nil || len(pods) != 1 {
		t.Fatalf("app pods must still be metered: %+v %v", pods, err)
	}
}

func TestAnUnreadableProjectDirectoryLeavesFunctionsUnmeteredButNotApps(t *testing.T) {
	base := fakeCluster{pods: []AppPod{{UID: "app-pod", ProjectID: "p1", AppID: "web"}}}
	functions := fakeFunctionPods{pods: []FunctionPod{{UID: "fn-pod", Namespace: "ns-1"}}}
	broken := NamespaceProjects(func(context.Context) (map[string]string, error) { return nil, errors.New("db down") })
	pods, err := WithFunctionRuntimes(base, functions, broken).AppPods(context.Background())
	if err != nil || len(pods) != 1 || pods[0].UID != "app-pod" {
		t.Fatalf("%+v %v", pods, err)
	}
}

func TestTheNodesAreTheBaseClustersNodes(t *testing.T) {
	base := fakeCluster{nodes: []Node{{Name: "n1", Address: "a"}}}
	nodes, err := WithFunctionRuntimes(base, fakeFunctionPods{}, projectsByNamespace(nil)).Nodes(context.Background())
	if err != nil || len(nodes) != 1 {
		t.Fatalf("%+v %v", nodes, err)
	}
}

func TestAFunctionRuntimesCountersBecomeReadingsOfTheProjectsFunctionsApp(t *testing.T) {
	base := fakeCluster{nodes: []Node{{Name: "n1", Address: "10.0.0.1"}}}
	functions := fakeFunctionPods{pods: []FunctionPod{{UID: "fn-pod", Namespace: "ns-1", NodeName: "n1"}}}
	cluster := WithFunctionRuntimes(base, functions, projectsByNamespace(map[string]string{"ns-1": "p1"}))
	fetcher := fakeFetcher{"10.0.0.1": []PodNet{{UID: "fn-pod", At: t0, Rx: 3, Tx: 40}}}
	readings, err := NewKubeSource(cluster, fetcher).Read(context.Background())
	if err != nil || len(readings) != 1 {
		t.Fatalf("%+v %v", readings, err)
	}
	if readings[0].ProjectID != "p1" || readings[0].AppID != FunctionsAppID || readings[0].Tx != 40 {
		t.Errorf("reading %+v", readings[0])
	}
}
