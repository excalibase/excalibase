// Package proxyexec holds the fake engines to the single host's engine proxy: every command a unit test
// sees run in a container must be one the proxy admits. Fakes call Check; TestMain fails on Refusals.
package proxyexec

import (
	"encoding/json"
	"slices"
	"sync"

	"github.com/excalibase/provisioning-poc/internal/engineproxy"
)

var (
	mu      sync.Mutex
	refused []string
)

// Check records cmd if the proxy would refuse to run it in a database container.
func Check(cmd []string) {
	body, err := json.Marshal(map[string]any{"Cmd": cmd})
	if err == nil {
		err = engineproxy.CheckExecCommand(body, false)
	}
	if err == nil {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	if message := err.Error(); !slices.Contains(refused, message) {
		refused = append(refused, message)
	}
}

// Refusals are the proxy's answers to the commands it would not run.
func Refusals() []string {
	mu.Lock()
	defer mu.Unlock()
	return slices.Clone(refused)
}
