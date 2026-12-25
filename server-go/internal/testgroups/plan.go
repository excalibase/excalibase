package testgroups

import (
	"fmt"
	"slices"
	"strings"
)

// maxPattern stays under the kernel's limit for one argument (128 KiB).
const maxPattern = 120_000

// Run is one go test call: a package, and the names to pass to -run or -skip when its build also
// holds tests of the other group.
type Run struct {
	Dir     string
	Flag    string // "", "-run" or "-skip"
	Pattern string
	Tests   int
}

// Plan lists the go test calls of a group, one per package, the packages with the most tests first.
func Plan(tests []Test, group Group) ([]Run, error) {
	mine, others := map[string][]string{}, map[string][]string{}
	for _, test := range tests {
		switch {
		case test.Group == group:
			mine[test.Dir] = append(mine[test.Dir], test.Name)
		case group == Unit && test.Plain, group == Integration && test.Tagged:
			others[test.Dir] = append(others[test.Dir], test.Name)
		}
	}
	runs := make([]Run, 0, len(mine))
	for dir, names := range mine {
		run := Run{Dir: dir, Tests: len(names)}
		if len(others[dir]) > 0 {
			run.Flag, run.Pattern = "-run", pattern(names)
			if skip := pattern(others[dir]); len(skip) < len(run.Pattern) {
				run.Flag, run.Pattern = "-skip", skip
			}
		}
		if len(run.Pattern) > maxPattern {
			return nil, fmt.Errorf("%s: the test names take %d bytes, over %d", dir, len(run.Pattern), maxPattern)
		}
		runs = append(runs, run)
	}
	slices.SortFunc(runs, func(a, b Run) int {
		if a.Tests != b.Tests {
			return b.Tests - a.Tests
		}
		return strings.Compare(a.Dir, b.Dir)
	})
	return runs, nil
}

func pattern(names []string) string { return "^(" + strings.Join(names, "|") + ")$" }
