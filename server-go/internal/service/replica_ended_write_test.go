package service

import (
	"context"
	"errors"
	"testing"
)

// EXC-1552: a replica's cluster that was not written because the request ended is not taken for written.
func TestAReplicaClusterWriteWhoseRequestEndedIsNotASuccess(t *testing.T) {
	for _, ended := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(ended.Error(), func(t *testing.T) {
			p := newPromotable(t)
			access, err := replicaStreaming(p.replica, p.source)
			if err != nil {
				t.Fatal(err)
			}
			name := p.replica.Infra.PostgresCluster()
			built := p.kube.CRDs[p.replica.Namespace+"/"+name].DeepCopy()
			p.kube.UpdateCRDError = ended
			if err := (&kubeReplicaBuilder{s: p.svc}).replaceCluster(context.Background(), p.replica.Namespace, name, built); !errors.Is(err, ended) {
				t.Errorf("a repeated build: err = %v", err)
			}
			if err := p.svc.switchClusterOff(context.Background(), p.replica, p.source, access, nil); !errors.Is(err, ended) {
				t.Errorf("the promotion: err = %v", err)
			}
		})
	}
}
