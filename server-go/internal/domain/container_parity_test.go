package domain

import "testing"

func TestContainerParityIsCleanOnlyWhenEveryCountIsZero(t *testing.T) {
	if !(ContainerParity{}).Clean() {
		t.Error("zero counts are clean")
	}
	for name, parity := range map[string]ContainerParity{
		"errors":   {UnresolvedErrors: 1},
		"missing":  {MissingContainerID: 1},
		"dangling": {DanglingContainerID: 1},
		"drift":    {Drift: 1},
		"gaps":     {ContainerTableGaps: 1},
	} {
		if parity.Clean() {
			t.Errorf("%s must not be clean", name)
		}
	}
}
