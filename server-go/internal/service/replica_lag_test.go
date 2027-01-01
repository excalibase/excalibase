package service

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func lagOf(streaming bool, bytes int64, seconds float64) domain.ReplicaLag {
	return domain.ReplicaLag{Streaming: streaming, Bytes: &bytes, Seconds: &seconds}
}

func TestParseReplicaLag(t *testing.T) {
	cases := map[string]struct {
		out  string
		want domain.ReplicaLag
	}{
		"streaming and behind":              {"4096|2.5|streaming", lagOf(true, 4096, 2.5)},
		"caught up: an idle source's clock": {"0|900.2|streaming", lagOf(true, 0, 0)},
		"not receiving, no row":             {"", domain.ReplicaLag{}},
		"not streaming but a row":           {"10|1|stopping", lagOf(false, 10, 1)},
		"a negative number is none":         {"-5|-1|streaming", lagOf(true, 0, 0)},
	}
	for name, c := range cases {
		got, err := parseReplicaLag(c.out)
		if err != nil || !reflect.DeepEqual(*got, c.want) {
			t.Errorf("%s: %s %v, want %s", name, asJSON(t, got), err, asJSON(t, c.want))
		}
	}
	for _, bad := range []string{"1|2", "x|1|streaming", "1|y|streaming", "1|2|streaming|extra"} {
		if _, err := parseReplicaLag(bad); err == nil {
			t.Errorf("%q was read", bad)
		}
	}
}

func TestReplicaLag_IsReadOnTheReplicaItself(t *testing.T) {
	p := newPromotable(t)
	p.kube.ExecAnswer = func(cmd []string) (string, error) {
		joined := strings.Join(cmd, " ")
		if strings.Contains(joined, "pg_stat_wal_receiver") && strings.Contains(joined, "pg_last_xact_replay_timestamp") {
			return "2048|1.5|streaming\n", nil
		}
		return "", errors.New("unexpected " + joined)
	}
	lag, err := p.svc.ReplicaLag(context.Background(), p.replica)
	if err != nil || !lag.Streaming || *lag.Bytes != 2048 || *lag.Seconds != 1.5 {
		t.Fatalf("lag %+v, %v", lag, err)
	}
	if !strings.Contains(p.kube.Calls[len(p.kube.Calls)-1], p.replica.Namespace+"/") {
		t.Errorf("the lag was not read in the replica's namespace: %v", p.kube.Calls)
	}
}

func TestReplicaLag_OnlyARunningReplicaHasOne(t *testing.T) {
	p := newPromotable(t)
	building := p.replica.Clone()
	building.Status = string(domain.StatusProvisioning)
	primary := p.source
	for name, inst := range map[string]*domain.DatabaseInstance{"a replica being built": building, "a primary": primary} {
		if _, err := p.svc.ReplicaLag(context.Background(), inst); err == nil {
			t.Errorf("%s has a lag", name)
		}
	}
	p.kube.ExecError[p.replica.Namespace+"/"+p.replica.Infra.PostgresCluster()+"-1"] = errors.New("exec refused")
	if _, err := p.svc.ReplicaLag(context.Background(), p.replica); err == nil {
		t.Error("a database that cannot be asked gave a lag")
	}
}
