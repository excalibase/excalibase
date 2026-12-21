package permissions

import (
	"encoding/json"
	"os"
	"testing"
)

// The golden list is shared with the engine (excalibase-graphql, test resource
// permissions/engine-contract.json). EXC-1068: the platform stored an update
// permission without "check", the engine refused the whole project's document.
// The invariant: whatever the platform accepts, the engine reads.
type contractShape struct {
	Name string          `json:"name"`
	Op   string          `json:"op"`
	Body json.RawMessage `json:"body"`
}

type contractFile struct {
	Accepted []contractShape `json:"accepted"`
	Refused  []contractShape `json:"refused"`
}

func loadContract(t *testing.T) contractFile {
	t.Helper()
	raw, err := os.ReadFile("testdata/engine-contract.json")
	if err != nil {
		t.Fatal(err)
	}
	var contract contractFile
	if err := json.Unmarshal(raw, &contract); err != nil {
		t.Fatal(err)
	}
	if len(contract.Accepted) == 0 || len(contract.Refused) == 0 {
		t.Fatal("the golden list is empty")
	}
	return contract
}

func TestContract_PlatformAcceptsWhatTheEngineReads(t *testing.T) {
	for _, shape := range loadContract(t).Accepted {
		if _, err := NormalizePermission(shape.Op, shape.Body); err != nil {
			t.Errorf("%s %s must be accepted: %v", shape.Op, shape.Body, err)
		}
	}
}

func TestContract_PlatformRefusesWhatTheEngineRefuses(t *testing.T) {
	for _, shape := range loadContract(t).Refused {
		t.Run(shape.Name, func(t *testing.T) {
			if _, err := NormalizePermission(shape.Op, shape.Body); err == nil {
				t.Fatalf("%s %s must be refused", shape.Op, shape.Body)
			}
		})
	}
}

func TestNormalizePermission_UpdateWithoutCheckSaysHowToAllowAny(t *testing.T) {
	_, err := NormalizePermission("update", []byte(`{"filter":{},"columns":"*"}`))
	if err == nil {
		t.Fatal("an update without check must be refused")
	}
	want := `an update permission needs "check"; use {} to allow any new values`
	if err.Error() != want {
		t.Fatalf("got %q, want %q", err, want)
	}
}
