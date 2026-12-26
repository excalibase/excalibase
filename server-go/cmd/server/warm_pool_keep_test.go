package main

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/warmpool"
	"k8s.io/client-go/kubernetes/fake"
)

// replicatedKube answers the replication query with one outside reader.
type replicatedKube struct{ *k8s.Client }

func (replicatedKube) ExecInPod(context.Context, string, string, string, []string) (string, error) {
	return "1|0\n", nil
}

// The sleep loop the server builds holds both the platform's rules and the
// replication rule.
func TestServerless_TheBuiltSleepLoopAsksEveryKeepAwakeRule(t *testing.T) {
	t.Setenv("SERVERLESS_WAKER_INGRESS", "cilium")
	cfg := warmPoolConfig("k8s")
	cfg.ServerlessIdleMinutes, cfg.PodNamespace = 30, "excalibase"
	kube := replicatedKube{k8s.NewClientFromInterfaces(fake.NewClientset(), nil)}
	parts, err := buildWarmPool(cfg, (*pgstore.Store)(nil), kube, standingLeader{}, noAfterWake)
	if err != nil {
		t.Fatal(err)
	}
	platform := func(_ context.Context, db warmpool.Database) (string, error) {
		if db.ProjectID == "with-a-function" {
			return "a function", nil
		}
		return "", nil
	}
	waker, err := buildServerless(cfg, (*pgstore.Store)(nil), kube, parts, standingLeader{}, platform)
	if err != nil {
		t.Fatal(err)
	}
	for project, want := range map[string]string{"with-a-function": "a function", "bare": warmpool.ReasonReplicationReader} {
		got, err := waker.loop.KeptAwake(context.Background(), warmpool.Database{ProjectID: project})
		if err != nil || got != want {
			t.Errorf("%s: %q, %v; want %q", project, got, err, want)
		}
	}
}
