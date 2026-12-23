package apphost

import (
	"errors"
	"fmt"
	"slices"
)

// ErrReservedEnvName is a variable an app may not be given.
var ErrReservedEnvName = errors.New("reserved environment variable")

// reservedEnvNames is the one list of names refused on an app: the dynamic loader reads them before the
// image's own program runs, so a wrong value stops the container from starting. Everything else is the
// customer's: an app's container gets no variable from the platform that one of theirs could clash with.
var reservedEnvNames = []string{"LD_AUDIT", "LD_PRELOAD"}

// CheckReservedEnv refuses a reserved name that next adds. An app that already holds one may keep or drop it.
func CheckReservedEnv(held, next []EnvVar) error {
	for _, variable := range next {
		if !slices.ContainsFunc(held, func(old EnvVar) bool { return old.Name == variable.Name }) {
			if err := refuseReservedName(variable.Name); err != nil {
				return err
			}
		}
	}
	return nil
}

// CheckReservedPreviewVariables is CheckReservedEnv for the variables only previews have. A shared one is
// a copy of what the app already runs with.
func CheckReservedPreviewVariables(held, next []PreviewVariable) error {
	for _, variable := range next {
		kept := slices.ContainsFunc(held, func(old PreviewVariable) bool {
			return old.Name == variable.Name && old.From == PreviewFromOwn
		})
		if variable.From == PreviewFromOwn && !kept {
			if err := refuseReservedName(variable.Name); err != nil {
				return err
			}
		}
	}
	return nil
}

func refuseReservedName(name string) error {
	if !slices.Contains(reservedEnvNames, name) {
		return nil
	}
	return fmt.Errorf("%w: %s cannot be set, because the system loads what it names before your program and a wrong value stops the container from starting",
		ErrReservedEnvName, name)
}
