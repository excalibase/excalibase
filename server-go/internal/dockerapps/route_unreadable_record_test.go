package dockerapps

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// unreadable are the ways an app's record is lost to the runtime while its route is still served.
var unreadable = map[string]func(t *testing.T, record string){
	"damaged": func(t *testing.T, record string) {
		if err := os.WriteFile(record, []byte(`{"project":"proj-`), 0o644); err != nil {
			t.Fatal(err)
		}
	},
	"may not be read": func(t *testing.T, record string) {
		if err := os.Chmod(record, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := os.ReadFile(record); err == nil { // root reads it all the same
			if err := os.Remove(record); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(record, 0o700); err != nil {
				t.Fatal(err)
			}
		}
	},
}

// routedAppOf gives an app of the project a served route and answers the paths of its route and its record.
func routedAppOf(t *testing.T, h *harness, project, app string) (string, string) {
	t.Helper()
	if err := h.rt.updateRecord(project, app, func(record *appRecord) error {
		err := routedRecord(record)
		record.Host = app + "-" + project + ".apps.example.com"
		return err
	}); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(h.dir, project+"."+app)
	return base + ".caddy", base + ".json"
}

func served(t *testing.T, path string) bool {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Contains(string(raw), "reverse_proxy")
}

// EXC-1503: a project that is deleted leaves no address behind, also where the record of an app cannot be read.
func TestAWithdrawalEndsTheRouteOfAnAppWhoseRecordCannotBeRead(t *testing.T) {
	for name, spoil := range unreadable {
		t.Run(name, func(t *testing.T) { withdrawWithALostRecord(t, spoil) })
	}
}

func withdrawWithALostRecord(t *testing.T, spoil func(*testing.T, string)) {
	t.Helper()
	h := newHarness(t, nil)
	var told []string
	h.rt.warn = func(format string, args ...any) { told = append(told, fmt.Sprintf(format, args...)) }
	good, _ := routedAppOf(t, h, testProject, "app-good")
	lost, lostRecord := routedAppOf(t, h, testProject, "app-lost")
	spoil(t, lostRecord)
	// Projects whose id begins with this one's, one of them with a lost record of its own.
	longer, _ := routedAppOf(t, h, testProject+"d", "app-good")
	dashed, dashedRecord := routedAppOf(t, h, testProject+"-2", "app-lost")
	spoil(t, dashedRecord)

	for range 2 { // a deletion that is taken up again finds the same record
		told = nil
		if err := h.rt.WithdrawProjectWorkloads(context.Background(), testDB, k8s.WithdrawOptions{AppRoutes: true}); err != nil {
			t.Fatal(err)
		}
		if served(t, good) || served(t, lost) {
			t.Fatalf("still served: good %v, lost %v", served(t, good), served(t, lost))
		}
		log := strings.Join(told, "\n")
		if !strings.Contains(log, "app app-lost of project "+testProject+": its route was ended") || strings.Contains(log, "app-good") {
			t.Fatalf("the log does not name the app: %s", log)
		}
	}
	if !served(t, longer) || !served(t, dashed) {
		t.Fatalf("another project's route was ended: %v %v", served(t, longer), served(t, dashed))
	}
}

// A withdrawal that is not to touch routes leaves this one too.
func TestAWithdrawalWithoutRoutesLeavesAnUnreadableAppsRoute(t *testing.T) {
	h := newHarness(t, nil)
	lost, record := routedAppOf(t, h, testProject, "app-lost")
	unreadable["damaged"](t, record)
	if err := h.rt.WithdrawProjectWorkloads(context.Background(), testDB, k8s.WithdrawOptions{}); err != nil {
		t.Fatal(err)
	}
	if !served(t, lost) {
		t.Fatal("the route was ended")
	}
}

// The edge must not go on with a route that could not be ended: the withdrawal fails and names the app.
func TestAWithdrawalThatCannotEndAnUnreadableAppsRouteSaysSo(t *testing.T) {
	h := newHarness(t, nil)
	lost, record := routedAppOf(t, h, testProject, "app-lost")
	unreadable["damaged"](t, record)
	if err := os.Remove(lost); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(lost, 0o700); err != nil { // can neither be written nor truncated
		t.Fatal(err)
	}
	err := h.rt.WithdrawProjectWorkloads(context.Background(), testDB, k8s.WithdrawOptions{AppRoutes: true})
	if err == nil || !strings.Contains(err.Error(), "app-lost") {
		t.Fatalf("err = %v", err)
	}
}

// Deleting one app never needed its record to end the route.
func TestDeletingAnAppWhoseRecordCannotBeReadEndsItsRoute(t *testing.T) {
	for name, spoil := range unreadable {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, nil)
			lost, record := routedAppOf(t, h, testProject, "app-lost")
			spoil(t, record)
			if err := h.rt.DeleteAppWorkload(context.Background(), testDB, "app-lost", time.Second); err != nil {
				t.Fatal(err)
			}
			if served(t, lost) {
				t.Fatal("still served")
			}
		})
	}
}
