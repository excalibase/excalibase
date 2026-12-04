package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

func TestASingleHostSaysItsBansAreHostOnly(t *testing.T) {
	endpoints := singleHostEndpoints(t, false, map[string]provisioner.ContainerState{
		singleHostContainer: runningWithPorts(map[string]int{"5432": 32801}),
	})
	view, err := endpoints.Bans(context.Background(), "proj-docsvc001")
	if err != nil {
		t.Fatalf("Bans: %v", err)
	}
	if view.Mode != domain.DBBanModeHostOnly || !view.SingleHost || len(view.Bans) != 0 || !view.PublicEnabled {
		t.Fatalf("view %+v", view)
	}
	ban, err := domain.NewManualDBBan("proj-docsvc001", "203.0.113.7", 2, "", "u", banTestNow)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := endpoints.AddBan(context.Background(), "proj-docsvc001", ban); !errors.Is(err, ErrDBEndpointUnsupported) {
		t.Fatalf("AddBan: want ErrDBEndpointUnsupported, got %v", err)
	}
	if _, err := endpoints.RemoveBan(context.Background(), "proj-docsvc001", "203.0.113.7/32"); !errors.Is(err, ErrDBEndpointUnsupported) {
		t.Fatalf("RemoveBan: want ErrDBEndpointUnsupported, got %v", err)
	}
}

func TestASingleHostBanOfAnUnknownProjectIsAnError(t *testing.T) {
	endpoints := singleHostEndpoints(t, false, nil)
	if _, err := endpoints.Bans(context.Background(), "proj-unknown"); err == nil {
		t.Fatal("an unknown project has no bans to show")
	}
}
