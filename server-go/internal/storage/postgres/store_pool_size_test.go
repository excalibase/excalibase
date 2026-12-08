package postgres

import "testing"

func TestLifecycleLockConns_IsAShareOfTheMainPool(t *testing.T) {
	for main, want := range map[int]int{20: 10, 40: 20, 7: 3, 2: 2, 1: 2} {
		if got := LifecycleLockConns(main); got != want {
			t.Errorf("main pool %d -> %d lock connections, want %d", main, got, want)
		}
	}
}

func TestInnerLockConns_MatchesTheLifecyclePool(t *testing.T) {
	for _, main := range []int{1, 7, 20, 40, 400} {
		if got, want := InnerLockConns(main), LifecycleLockConns(main); got != want {
			t.Errorf("main pool %d -> %d inner connections, want the lifecycle pool's %d", main, got, want)
		}
	}
}

func TestDeployLockHolders_AreASmallShareOfTheInnerPool(t *testing.T) {
	for main, want := range map[int]int{20: 2, 10: 1, 2: 1, 40: 4} {
		if got := DeployLockHolders(main); got != want {
			t.Errorf("DeployLockHolders(%d) = %d, want %d", main, got, want)
		}
	}
}
