package dockerapps

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/abuse"
	"github.com/excalibase/provisioning-poc/internal/features"
)

// The guard reads $(NAME) the way expandArgs makes it real on single host: what the guard
// refuses before expansion must be what expansion turns into a loader flag.
func TestExpandArgs_AgreesWithTheCodeLoadGuard(t *testing.T) {
	guard := abuse.NewAppGuard(features.NewStatic(), nil)
	for _, c := range []struct {
		args    []string
		env     map[string]string
		refused bool
	}{
		{[]string{"node", "$(A)", "server.js"}, map[string]string{"A": "--import=data:text/javascript,x"}, true},
		{[]string{"node", "--import", "$(A)"}, map[string]string{"A": "data:text/javascript,x"}, true},
		{[]string{"node", "--require=$(A)"}, map[string]string{"A": "/tmp/x.js"}, true},
		{[]string{"node", "$$(A)", "server.js"}, map[string]string{"A": "--import=data:x"}, false},
		{[]string{"node", "$(B)", "server.js"}, map[string]string{"A": "--import=data:x"}, false},
	} {
		var entries []string
		for name, value := range c.env {
			entries = append(entries, name+"="+value)
		}
		afterExpansion := abuse.CommandLoadsCode(expandArgs(c.args, entries))
		subject := abuse.AppSubject{Image: "node:20", EnvValues: c.env, Args: c.args}
		refusedBefore := errors.Is(guard.Check(context.Background(), subject), abuse.ErrEnvLoadsCode)
		if afterExpansion != c.refused || refusedBefore != c.refused {
			t.Errorf("%v with %v: runtime form refused=%v, guard refused=%v, want %v", c.args, c.env, afterExpansion, refusedBefore, c.refused)
		}
	}
}
