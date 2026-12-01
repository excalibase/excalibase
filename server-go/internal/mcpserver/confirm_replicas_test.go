package mcpserver

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-914: a token minted on one replica is what the caller sends to whichever
// replica the next request reaches.
func TestATokenMintedByOneInstanceIsRedeemedByAnotherExactlyOnce(t *testing.T) {
	ctx := context.Background()
	first, second := newTestConfirmations()
	other, _ := newTestConfirmations()
	shareConfirmations(first, other)
	_ = second

	token, _, err := first.issue(ctx, userOne, "delete_app", target)
	if err != nil {
		t.Fatal(err)
	}
	if err := other.redeem(ctx, userOne, token, "delete_app", target); err != nil {
		t.Fatalf("the other instance refused a token the first minted: %v", err)
	}
	for name, instance := range map[string]*confirmations{"first": first, "other": other} {
		if err := instance.redeem(ctx, userOne, token, "delete_app", target); err == nil {
			t.Errorf("%s instance redeemed a spent token", name)
		}
	}
}

func TestARacedTokenIsRedeemedByExactlyOneInstance(t *testing.T) {
	ctx := context.Background()
	first, _ := newTestConfirmations()
	other, _ := newTestConfirmations()
	shareConfirmations(first, other)
	token, _, err := first.issue(ctx, userOne, "delete_app", target)
	if err != nil {
		t.Fatal(err)
	}
	var won atomic.Int32
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			instance := first
			if i%2 == 1 {
				instance = other
			}
			if instance.redeem(ctx, userOne, token, "delete_app", target) == nil {
				won.Add(1)
			}
		}()
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Fatalf("%d redeems of one token succeeded, want exactly 1", won.Load())
	}
}

func TestTheOtherInstanceKeepsTheLimitsAndBindings(t *testing.T) {
	ctx := context.Background()
	first, _ := newTestConfirmations()
	other, _ := newTestConfirmations()
	shareConfirmations(first, other)
	for range maxPendingPerUser {
		if _, _, err := first.issue(ctx, userOne, "delete_app", target); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := other.issue(ctx, userOne, "delete_app", target); err == nil {
		t.Error("a user held more than the cap by minting on two instances")
	}
	token, _, _ := first.issue(ctx, userTwo, "delete_app", target)
	if err := other.redeem(ctx, userOne, token, "delete_app", target); err == nil {
		t.Error("another caller redeemed the token on the other instance")
	}
	if err := other.redeem(ctx, userTwo, token, "delete_app", confirmTarget{project: "proj-a", id: "other"}); err == nil {
		t.Error("a token redeemed for another target on the other instance")
	}
	if err := other.redeem(ctx, userTwo, token, "delete_app", target); err == nil {
		t.Error("a token with a wrong target is still good")
	}
}

// shareConfirmations makes two instances read one store, as two replicas
// reading the platform database do.
func shareConfirmations(first, other *confirmations) {
	other.store = first.store
	other.now = first.now
}

type downStore struct{ storage.MCPConfirmStore }

var errStoreDown = errors.New("platform database unreachable")

func (downStore) PutMCPConfirmation(context.Context, storage.MCPConfirmation, time.Time, int, int) error {
	return errStoreDown
}

func (downStore) TakeMCPConfirmation(context.Context, []byte, string, string) (storage.MCPConfirmation, bool, error) {
	return storage.MCPConfirmation{}, false, errStoreDown
}

// A store that cannot be read refuses; it never lets a delete through unconfirmed.
func TestAConfirmationStoreThatIsDownRefusesBothSteps(t *testing.T) {
	ctx := context.Background()
	down := confirmationsOn(downStore{})
	if _, _, err := down.issue(ctx, userOne, "delete_app", target); !errors.Is(err, errStoreDown) {
		t.Errorf("issue: %v", err)
	}
	if err := down.redeem(ctx, userOne, confirmPrefix+"abc", "delete_app", target); !errors.Is(err, errStoreDown) {
		t.Errorf("redeem: %v", err)
	}
}
