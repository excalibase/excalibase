package k8s

import (
	"context"
	"errors"
	"maps"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// EXC-1370: a restore of one copy reads a held copy of its mysqld settings, events off, until it is opened.

const (
	eventsNS      = "org-proj"
	eventsCluster = "proj-mysql"
	eventsOwn     = eventsCluster + mysqlSettingsSuffix + "-0123456789"
)

var errRefused = errors.New("forbidden")

func ownSettings(data map[string]interface{}) *unstructured.Unstructured {
	own := &unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": "v1", "kind": "ConfigMap"}}
	own.SetName(eventsOwn)
	own.SetNamespace(eventsNS)
	if data != nil {
		own.Object["data"] = data
	}
	return own
}

func clusterNaming(copies int64, settings string) *unstructured.Unstructured {
	cluster := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "moco.cybozu.com/v1beta2", "kind": "MySQLCluster",
		"spec": map[string]interface{}{replicasSpecField: copies, mocoSettingsField: settings},
	}}
	cluster.SetName(eventsCluster)
	cluster.SetNamespace(eventsNS)
	return cluster
}

func stored(mock *MockClient, objects ...*unstructured.Unstructured) {
	for _, object := range objects {
		mock.CRDs[eventsNS+"/"+object.GetName()] = object.DeepCopy()
	}
}

// heldLab is a database whose cluster of so many copies reads a held copy.
func heldLab(t *testing.T, copies int64) (*MockClient, *unstructured.Unstructured) {
	t.Helper()
	mock := NewMockClient()
	stored(mock, ownSettings(map[string]interface{}{"max_connections": "50"}))
	held, err := HoldMySQLEvents(context.Background(), mock, clusterNaming(1, eventsOwn))
	if err != nil {
		t.Fatal(err)
	}
	if err := unstructured.SetNestedField(held.Object, copies, "spec", replicasSpecField); err != nil {
		t.Fatal(err)
	}
	stored(mock, held)
	mock.Calls = nil
	return mock, held
}

func writeCalls(mock *MockClient) (count int) {
	for _, call := range mock.Calls {
		if call[0] != 'G' && call[0] != 'L' {
			count++
		}
	}
	return count
}

func dataOf(mock *MockClient, name string) map[string]string {
	object, there := mock.CRDs[eventsNS+"/"+name]
	if !there {
		return nil
	}
	data, _, _ := unstructured.NestedStringMap(object.Object, "data")
	return data
}

func TestOneCopyReadsAHeldCopyWithTheSchedulerOff(t *testing.T) {
	for name, tc := range map[string]struct {
		data   map[string]interface{}
		labels map[string]string
		want   map[string]string
	}{
		"data and labels": {map[string]interface{}{"max_connections": "50"}, map[string]string{"app": "db"},
			map[string]string{"max_connections": "50", "event_scheduler": "OFF"}},
		"empty data, no labels": {nil, nil, map[string]string{"event_scheduler": "OFF"}},
	} {
		t.Run(name, func(t *testing.T) {
			mock := NewMockClient()
			own := ownSettings(tc.data)
			own.SetLabels(tc.labels)
			stored(mock, own)
			cluster := clusterNaming(1, eventsOwn)

			got, err := HoldMySQLEvents(context.Background(), mock, cluster)
			if err != nil || MySQLClusterSettingsName(cluster) != eventsOwn {
				t.Fatalf("err %v, the given cluster reads %q", err, MySQLClusterSettingsName(cluster))
			}
			requireHeldCopy(t, mock, MySQLClusterSettingsName(got), tc.want, tc.labels)
		})
	}
}

// requireHeldCopy is the named held copy, the only write, beside own settings left as they were.
func requireHeldCopy(t *testing.T, mock *MockClient, name string, want, labels map[string]string) {
	t.Helper()
	held := mock.CRDs[eventsNS+"/"+name]
	if held == nil || name == eventsOwn {
		t.Fatalf("reads %q, calls %v", name, mock.Calls)
	}
	if !maps.Equal(dataOf(mock, name), want) || !maps.Equal(held.GetLabels(), labels) {
		t.Errorf("data %v, labels %v", dataOf(mock, name), held.GetLabels())
	}
	if note := held.GetAnnotations()[settingsBeforeRestore]; note != eventsOwn {
		t.Errorf("note %q", note)
	}
	own := mock.CRDs[eventsNS+"/"+eventsOwn]
	if writeCalls(mock) != 1 || !maps.Equal(own.GetLabels(), labels) || dataOf(mock, eventsOwn)["event_scheduler"] != "" {
		t.Errorf("own settings rewritten: %v", mock.Calls)
	}
}

func TestThreeCopiesWriteNothing(t *testing.T) {
	mock := NewMockClient()
	stored(mock, ownSettings(nil))
	got, err := HoldMySQLEvents(context.Background(), mock, clusterNaming(3, eventsOwn))
	if err != nil || MySQLClusterSettingsName(got) != eventsOwn || writeCalls(mock) != 0 {
		t.Fatalf("reads %q, calls %v, err %v", MySQLClusterSettingsName(got), mock.Calls, err)
	}
}

func TestThreeCopiesOnAHeldCopyReadTheOwnSettingsAgain(t *testing.T) {
	mock, held := heldLab(t, 3)
	got, err := HoldMySQLEvents(context.Background(), mock, held)
	if err != nil || MySQLClusterSettingsName(got) != eventsOwn || writeCalls(mock) != 0 {
		t.Fatalf("reads %q, calls %v, err %v", MySQLClusterSettingsName(got), mock.Calls, err)
	}
}

func TestSettingsThatChooseForTheSchedulerAreLeft(t *testing.T) {
	mock := NewMockClient()
	stored(mock, ownSettings(map[string]interface{}{"event_scheduler": "ON"}))
	got, err := HoldMySQLEvents(context.Background(), mock, clusterNaming(1, eventsOwn))
	if err != nil || MySQLClusterSettingsName(got) != eventsOwn || writeCalls(mock) != 0 {
		t.Fatalf("reads %q, calls %v, err %v", MySQLClusterSettingsName(got), mock.Calls, err)
	}

	// A held copy is one of them: a restore that runs again writes nothing.
	mock, held := heldLab(t, 1)
	got, err = HoldMySQLEvents(context.Background(), mock, held)
	if err != nil || MySQLClusterSettingsName(got) != MySQLClusterSettingsName(held) || writeCalls(mock) != 0 {
		t.Fatalf("held again: reads %q, calls %v, err %v", MySQLClusterSettingsName(got), mock.Calls, err)
	}
}

func TestASecondRestoreHoldsUnderTheSameName(t *testing.T) {
	mock, held := heldLab(t, 1)
	again, err := HoldMySQLEvents(context.Background(), mock, clusterNaming(1, eventsOwn))
	if err != nil || MySQLClusterSettingsName(again) != MySQLClusterSettingsName(held) {
		t.Fatalf("reads %q, first %q, err %v", MySQLClusterSettingsName(again), MySQLClusterSettingsName(held), err)
	}
}

func TestEventsThatCannotBeHeldNameNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		settings string
		broken   func(*MockClient)
		says     string
	}{
		"the cluster names no settings": {"", func(*MockClient) {}, "names no mysqld settings"},
		"the settings cannot be read":   {eventsOwn, func(m *MockClient) { delete(m.CRDs, eventsNS+"/"+eventsOwn) }, "read the mysqld settings"},
		"the write is refused":          {eventsOwn, func(m *MockClient) { m.CRDError = errRefused }, "forbidden"},
	} {
		t.Run(name, func(t *testing.T) {
			mock := NewMockClient()
			stored(mock, ownSettings(nil))
			tc.broken(mock)
			got, err := HoldMySQLEvents(context.Background(), mock, clusterNaming(1, tc.settings))
			if err == nil || !strings.Contains(err.Error(), tc.says) || (got != nil && MySQLClusterSettingsName(got) != tc.settings) {
				t.Fatalf("got %v, err %v", got, err)
			}
		})
	}
}

func TestOwnSettingsThatAreGoneAreNotNamed(t *testing.T) {
	mock, held := heldLab(t, 3)
	delete(mock.CRDs, eventsNS+"/"+eventsOwn)
	got, err := HoldMySQLEvents(context.Background(), mock, held)
	if err == nil || MySQLClusterSettingsName(got) != MySQLClusterSettingsName(held) {
		t.Fatalf("reads %q, err %v", MySQLClusterSettingsName(got), err)
	}
	if own, err := MySQLSettingsBeforeRestore(context.Background(), mock, held); err == nil || own != "" {
		t.Fatalf("own %q, err %v", own, err)
	}
	// Nor where the held copy the cluster reads is gone.
	delete(mock.CRDs, eventsNS+"/"+MySQLClusterSettingsName(held))
	if own, err := MySQLSettingsBeforeRestore(context.Background(), mock, held); err == nil || own != "" {
		t.Fatalf("held copy gone: own %q, err %v", own, err)
	}
}

func TestAHeldCopyWithAnEmptyNoteIsNoneOfOurs(t *testing.T) {
	mock, held := heldLab(t, 1)
	name := MySQLClusterSettingsName(held)
	mock.CRDs[eventsNS+"/"+name].SetAnnotations(map[string]string{settingsBeforeRestore: ""})
	own, err := MySQLSettingsBeforeRestore(context.Background(), mock, held)
	if err != nil || own != "" {
		t.Fatalf("own %q, err %v", own, err)
	}
	if err := RemoveUnusedMySQLSettings(context.Background(), mock, held); err != nil {
		t.Fatal(err)
	}
	if MySQLClusterSettingsName(mock.CRDs[eventsNS+"/"+eventsCluster]) != name || dataOf(mock, name) == nil {
		t.Errorf("the named settings were changed: %v", mock.Calls)
	}
}

func TestTheCleanupKeepsWhatAShutClusterNeeds(t *testing.T) {
	mock, held := heldLab(t, 1)
	if err := RemoveUnusedMySQLSettings(context.Background(), mock, WithRestoreShut(held)); err != nil {
		t.Fatal(err)
	}
	if writeCalls(mock) != 0 || dataOf(mock, eventsOwn) == nil {
		t.Errorf("calls %v", mock.Calls)
	}
}

func TestTheCleanupGivesAnOpenClusterItsOwnSettingsBack(t *testing.T) {
	mock, held := heldLab(t, 1)
	name := MySQLClusterSettingsName(held)
	if err := RemoveUnusedMySQLSettings(context.Background(), mock, held); err != nil {
		t.Fatal(err)
	}
	open := mock.CRDs[eventsNS+"/"+eventsCluster]
	if MySQLClusterSettingsName(open) != eventsOwn || dataOf(mock, name) == nil || dataOf(mock, eventsOwn) == nil {
		t.Fatalf("reads %q, calls %v", MySQLClusterSettingsName(open), mock.Calls)
	}
	// The next call removes the copy, as it does one a restore wrote and then died before naming.
	if err := RemoveUnusedMySQLSettings(context.Background(), mock, open); err != nil {
		t.Fatal(err)
	}
	if dataOf(mock, name) != nil || dataOf(mock, eventsOwn) == nil {
		t.Errorf("calls %v", mock.Calls)
	}
}

func TestTheCleanupReportsWhatItCouldNotDo(t *testing.T) {
	for name, broken := range map[string]func(*MockClient, string){
		"the write is refused":        func(m *MockClient, _ string) { m.UpdateCRDError = errRefused },
		"the own settings are gone":   func(m *MockClient, _ string) { delete(m.CRDs, eventsNS+"/"+eventsOwn) },
		"the named settings are gone": func(m *MockClient, held string) { delete(m.CRDs, eventsNS+"/"+held) },
	} {
		t.Run(name, func(t *testing.T) {
			mock, held := heldLab(t, 1)
			broken(mock, MySQLClusterSettingsName(held))
			if err := RemoveUnusedMySQLSettings(context.Background(), mock, held); err == nil {
				t.Fatal("nothing reported")
			}
			if got := MySQLClusterSettingsName(mock.CRDs[eventsNS+"/"+eventsCluster]); got != MySQLClusterSettingsName(held) {
				t.Errorf("reads %q", got)
			}
		})
	}
}
