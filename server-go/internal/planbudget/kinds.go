package planbudget

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
)

// ErrUnknownKind refuses a service kind the budget has no size rule for: an
// unknown kind is never admitted as free.
var ErrUnknownKind = errors.New("plan budget: no size rule is registered for this kind of service")

// KindReserver says what one service of a kind holds against its org's budget,
// from the service's stored record and its status.
type KindReserver interface {
	Reserved(record []byte, status string) (Size, error)
}

// Kinds maps a kind of service to the rule that sizes it. A new kind (Valkey,
// OpenSearch) registers one rule and the budget can admit it.
type Kinds struct {
	mu    sync.RWMutex
	rules map[string]KindReserver
}

type appKind struct{}

func (appKind) Reserved(record []byte, status string) (Size, error) {
	if status == "" {
		return ReservedApp(record)
	}
	return ReservedAppAs(record, status)
}

type functionsKind struct{}

func (functionsKind) Reserved(record []byte, _ string) (Size, error) {
	var plan struct {
		Tier string `json:"tier"`
	}
	if len(record) > 0 {
		if err := json.Unmarshal(record, &plan); err != nil {
			return Size{}, fmt.Errorf("read functions record: %w", err)
		}
	}
	return ReservedFunctions(plan.Tier), nil
}

// DefaultKinds is the registry with the kinds the budget sizes today: apps and
// functions. A database is sized from its own columns (ReservedDatabase), not
// from a record, so it is not a registered kind.
func DefaultKinds() *Kinds {
	return &Kinds{rules: map[string]KindReserver{KindApp: appKind{}, KindFunctions: functionsKind{}}}
}

// Register adds the rule for a new kind; an existing kind is never replaced.
func (k *Kinds) Register(kind string, rule KindReserver) error {
	if kind == "" || rule == nil {
		return errors.New("plan budget: a kind needs a name and a rule")
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if _, exists := k.rules[kind]; exists {
		return fmt.Errorf("plan budget: kind %q already has a rule", kind)
	}
	k.rules[kind] = rule
	return nil
}

// ReservedSize is what one service of the kind holds in the given status.
func (k *Kinds) ReservedSize(kind string, record []byte, status string) (Size, error) {
	k.mu.RLock()
	rule, ok := k.rules[kind]
	k.mu.RUnlock()
	if !ok {
		return Size{}, fmt.Errorf("%w: %q", ErrUnknownKind, kind)
	}
	return rule.Reserved(record, status)
}
