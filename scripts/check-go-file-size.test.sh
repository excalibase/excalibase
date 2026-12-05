#!/usr/bin/env bash
# Pins what check-go-file-size.sh refuses: a Go file past the limit that is not on the exceptions
# list, a listed file that grew past its recorded size, and a list entry with a malformed line.
set -uo pipefail
script="$(cd "$(dirname "$0")" && pwd)/check-go-file-size.sh"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
cd "$work"
git init -q . && mkdir pkg

fail() { echo "FAIL: $1"; exit 1; }
lines() { awk -v n="$1" 'BEGIN { print "package p"; for (i = 1; i < n; i++) print "var v" i " = " i }'; }
run() { bash "$script" "$@" 2>&1; }

: >exceptions.txt
lines 800 >pkg/ok.go
git add -A
run exceptions.txt >/dev/null || fail "a file of exactly 800 lines is allowed"

lines 801 >pkg/big.go
git add -A
out=$(run exceptions.txt) && fail "a new file of 801 lines must be refused"
grep -q 'pkg/big.go' <<<"$out" || fail "the refusal must name the file"

echo "801 pkg/big.go" >exceptions.txt
run exceptions.txt >/dev/null || fail "a listed file at its recorded size is allowed"

lines 802 >pkg/big.go
git add -A
out=$(run exceptions.txt) && fail "a listed file that grew must be refused"
grep -q '802' <<<"$out" || fail "the refusal must give the new size"

lines 700 >pkg/big.go
git add -A
out=$(run exceptions.txt) || fail "a listed file that shrank is allowed"
grep -q 'lower' <<<"$out" || fail "a shrunk file must be told to lower its recorded size"

echo "not a line" >exceptions.txt
run exceptions.txt >/dev/null && fail "a malformed exceptions line must be refused"

: >exceptions.txt
rm pkg/big.go; git add -A
printf 'package p\n' >pkg/generated.pb.go; git add -A
run exceptions.txt >/dev/null || fail "small files pass"
echo "ok"
