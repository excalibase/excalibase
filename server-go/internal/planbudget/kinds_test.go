package planbudget

import (
	"errors"
	"testing"
)

type fixedKind struct{ size Size }

func (f fixedKind) Reserved(_ []byte, status string) (Size, error) {
	if status == "DELETING" {
		return Size{}, nil
	}
	return f.size, nil
}

func TestBudgetInterfaceReservedSizePerKind(t *testing.T) {
	kinds := DefaultKinds()
	app := []byte(`{"tier":"FREE","replicas":1,"status":"ACTIVE","disk":{"size":"1Gi"}}`)
	want, err := ReservedApp(app)
	if err != nil {
		t.Fatal(err)
	}
	got, err := kinds.ReservedSize(KindApp, app, "")
	if err != nil || got != want {
		t.Fatalf("the app kind reserves what ReservedApp says: %+v, %v (want %+v)", got, err, want)
	}
	paused, err := kinds.ReservedSize(KindApp, app, "PAUSED")
	if err != nil || paused.CPUMilli != 0 || paused.DiskBytes != want.DiskBytes {
		t.Fatalf("a paused app keeps its disk and releases CPU: %+v, %v", paused, err)
	}
	functions, err := kinds.ReservedSize(KindFunctions, []byte(`{"tier":"STANDARD"}`), "")
	if err != nil || functions != ReservedFunctions("STANDARD") {
		t.Fatalf("functions: %+v, %v", functions, err)
	}
}

func TestBudgetInterfaceReservedSizePerKindTakesANewKind(t *testing.T) {
	kinds := DefaultKinds()
	cache := Size{CPUMilli: 250, MemoryBytes: 256 << 20, DiskBytes: 1 << 30, Services: 1}
	if err := kinds.Register("valkey", fixedKind{cache}); err != nil {
		t.Fatal(err)
	}
	if got, err := kinds.ReservedSize("valkey", nil, "ACTIVE"); err != nil || got != cache {
		t.Fatalf("a registered kind reserves its own size: %+v, %v", got, err)
	}
	if got, _ := kinds.ReservedSize("valkey", nil, "DELETING"); !got.IsZero() {
		t.Fatalf("a deleting service holds nothing: %+v", got)
	}
}

// A kind the budget has never heard of must not be admitted as free.
func TestBudgetInterfaceRefusesAnUnknownKind(t *testing.T) {
	_, err := DefaultKinds().ReservedSize("opensearch", nil, "ACTIVE")
	if !errors.Is(err, ErrUnknownKind) {
		t.Fatalf("an unregistered kind is refused, got %v", err)
	}
}

func TestBudgetInterfaceRefusesToRegisterTwiceOrAnEmptyKind(t *testing.T) {
	kinds := DefaultKinds()
	if err := kinds.Register(KindApp, fixedKind{}); err == nil {
		t.Error("a built-in kind cannot be replaced")
	}
	if err := kinds.Register("", fixedKind{}); err == nil {
		t.Error("a kind needs a name")
	}
	if err := kinds.Register("valkey", nil); err == nil {
		t.Error("a kind needs a reserver")
	}
}
