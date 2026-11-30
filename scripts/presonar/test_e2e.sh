#!/usr/bin/env bash
# Runs presonar.sh end to end in a throwaway repo: a real violation on the branch fails it, a violation that only
# main touched (the branch is behind main) does not. Downloads golangci-lint like presonar.sh does.
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
SCRIPT="$HERE/../presonar.sh"
FIX="$HERE/fixtures/gotrips"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@t GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t
cd "$tmp"
git init -q -b main
mkdir server-go
cp "$FIX/go.mod" "$HERE/../../server-go/.golangci-presonar.yml" server-go/
cp "$FIX/clean.go" server-go/clean.go
cp "$FIX/trips.go" server-go/old.go
git add -A && git commit -q -m base
git checkout -q -b feature
cat > server-go/added.go <<'GO'
package fixtures

func tangledByBranch(xs []int, x int) int {
	n := 0
	for _, i := range xs {
		if i > x {
			for _, j := range xs {
				if j > i {
					if j%2 == 0 && i%3 == 0 || j == x {
						n++
					} else if j == 3 {
						n--
					}
				}
			}
		}
	}
	return n
}
GO
git add -A && git commit -q -m "branch adds a violation"
git checkout -q main
rm server-go/old.go
git add -A && git commit -q -m "main removes the old violation"
git checkout -q feature

if out="$(BASE=main "$SCRIPT" 2>&1)"; then echo "FAIL: a real violation on the branch passed"; echo "$out"; exit 1; fi
grep -q "added.go" <<<"$out" || { echo "FAIL: branch violation not reported"; echo "$out"; exit 1; }
grep -q "gocognit" <<<"$out" || { echo "FAIL: gocognit finding missing"; exit 1; }
if grep -q "old.go" <<<"$out"; then echo "FAIL: main's file was charged to the branch"; exit 1; fi

git reset -q --hard HEAD~1
BASE=main "$SCRIPT" >/dev/null 2>&1 || { echo "FAIL: a branch behind main with no changes of its own failed"; exit 1; }
echo ok
