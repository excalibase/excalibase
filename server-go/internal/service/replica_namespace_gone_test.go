package service

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A replica's access lives in its source's namespace. A source whose namespace is confirmed gone took the access with
// it, and every call into it is Forbidden: the replica's removal must not wait on that.
func TestRemoveReplicaAccess_ASourceNamespaceConfirmedGoneHoldsNoAccess(t *testing.T) {
	svc, kube, _ := builtReplicaSetup(t)
	replica := createReplica(t, svc)
	source, _ := svc.store.FindByProjectID(replicaSrcID)
	kube.ReplicaAccessErr = errNamespaceForbidden
	kube.Namespaces = map[string]bool{}
	kube.Calls = nil

	if err := svc.removeReplicaAccess(context.Background(), replica); err != nil {
		t.Fatalf("removeReplicaAccess: %v", err)
	}
	for _, call := range kube.Calls {
		if strings.HasPrefix(call, "RemoveReplicaStreamingAccess") {
			t.Fatalf("asked the gone namespace %s: %s", source.Namespace, call)
		}
	}
}

// Control: with the source's namespace present, or not confirmed gone, the refusal stands.
func TestRemoveReplicaAccess_ASourceNamespaceNotConfirmedGoneKeepsItsError(t *testing.T) {
	svc, kube, _ := builtReplicaSetup(t)
	replica := createReplica(t, svc)
	source, _ := svc.store.FindByProjectID(replicaSrcID)
	kube.ReplicaAccessErr = errNamespaceForbidden

	kube.Namespaces = map[string]bool{source.Namespace: true}
	if err := svc.removeReplicaAccess(context.Background(), replica); !errors.Is(err, errNamespaceForbidden) {
		t.Fatalf("a namespace that exists keeps the error: %v", err)
	}
	kube.Namespaces = map[string]bool{}
	kube.NamespaceExistsError = errNamespaceForbidden
	if err := svc.removeReplicaAccess(context.Background(), replica); !errors.Is(err, errNamespaceForbidden) {
		t.Fatalf("a namespace that cannot be read keeps the error: %v", err)
	}
}
