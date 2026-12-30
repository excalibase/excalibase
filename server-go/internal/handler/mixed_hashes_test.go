package handler

import (
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// The day of the update one line holds accounts with the former hash and with
// today's: each gets the right answer, and the line stays usable (EXC-1419).
func TestOldAndNewHashesInOneLine(t *testing.T) {
	t.Cleanup(auth.ConfigurePasswordGate(1, time.Minute))
	const people = 12
	r, h, password := officeRouter(t, people, nil)
	store := h.userStore.(*mockUserStore)
	former := hashedAt(password, 64*1024, 3, 4)
	for _, u := range []string{"u0", "u2", "u4", "u6", "u8", "u10"} {
		store.users[u].PasswordHash = former
	}
	var wg sync.WaitGroup
	right, wrong := make([]int, people), make([]int, people)
	for i := range people {
		wg.Add(2)
		go func() { defer wg.Done(); right[i] = loginFrom(r, office+":1", officeName(i), password) }()
		go func() {
			defer wg.Done()
			wrong[i] = loginFrom(r, office+":1", officeName(i), testutil.FixturePassword("not-it"))
		}()
	}
	wg.Wait()
	for i := range people {
		if right[i] != http.StatusOK || wrong[i] != http.StatusUnauthorized {
			t.Errorf("account %d: right password %d, wrong %d", i, right[i], wrong[i])
		}
		if code := loginFrom(r, office+":1", officeName(i), password); code != http.StatusOK {
			t.Errorf("account %d afterwards: %d", i, code)
		}
	}
}
