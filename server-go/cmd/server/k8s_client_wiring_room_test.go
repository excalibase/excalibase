package main

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

type recordingClient struct {
	k8s.KubeClient
	source k8s.AskedDisks
}

func (r *recordingClient) SetAskedDisks(source k8s.AskedDisks) { r.source = source }

// EXC-1191: without the record the room check counts only claims, so the server must hand it over.
func TestTheRoomCheckIsGivenThePlatformsRecord(t *testing.T) {
	client := &recordingClient{}
	holdRoomToRecords(client, func(context.Context) ([]k8s.AskedDisk, error) { return nil, nil })
	if client.source == nil {
		t.Fatal("the client was not given the record")
	}
	var _ interface{ SetAskedDisks(k8s.AskedDisks) } = (*k8s.Client)(nil)
	main, err := os.ReadFile("main.go")
	if err != nil || !strings.Contains(string(main), "holdRoomToRecords(k8sClient, provSvc.AskedDisks)") {
		t.Fatal("main no longer hands the room check the record")
	}
}
