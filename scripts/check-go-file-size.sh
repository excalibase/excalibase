#!/usr/bin/env bash
# Fails a change that makes a Go file longer than 800 lines (EXC-903). The files that were already
# longer are listed in go-file-size-exceptions.txt as "<lines> <path>": they may only shrink, and a file
# that shrinks must have its entry lowered in the same change, so the slack cannot be grown back.
#
# Usage, from the repository root: check-go-file-size.sh [exceptions-file [base-exceptions-file]]
# With a base file (the copy on the branch the change goes into) an entry may not be new or larger than
# there: nobody can list a file, or raise its size, to get past the check.
set -uo pipefail
limit=800
exceptions="${1:-scripts/go-file-size-exceptions.txt}"
base="${2:-}"
status=0
fail() { echo "::error::$*"; status=1; }

list=$(mktemp)
trap 'rm -f "$list"' EXIT
git ls-files -z '*.go' >"$list" || { echo "::error::git ls-files failed"; exit 1; }
declare -A is_tracked=()
files=()
while IFS= read -r -d '' path; do
  is_tracked["$path"]=1
  files+=("$path")
done <"$list"
[ "${#files[@]}" -gt 0 ] || { echo "::error::no tracked Go files found"; exit 1; }

parse() { # file, name of the associative array to fill
  local file="$1" line
  local -n target="$2"
  while IFS= read -r line || [ -n "$line" ]; do
    [ -z "$line" ] && continue
    if ! [[ "$line" =~ ^([1-9][0-9]{0,6})\ ([^[:space:]]+)$ ]]; then
      fail "$file: not '<lines> <path>' (lines 1 to 9999999, no leading zero): $line"
      continue
    fi
    if [ -n "${target[${BASH_REMATCH[2]}]:-}" ]; then
      fail "$file: ${BASH_REMATCH[2]} is listed twice"
      continue
    fi
    target["${BASH_REMATCH[2]}"]="${BASH_REMATCH[1]}"
  done <"$file"
}

[ -f "$exceptions" ] || { echo "::error::$exceptions is missing: the check has nothing to compare against"; exit 1; }
if [ -n "$base" ] && [ ! -f "$base" ]; then
  echo "::error::the base exceptions file $base is missing"
  exit 1
fi
declare -A recorded=() was=()
parse "$exceptions" recorded
if [ -n "$base" ]; then
  parse "$base" was
  for path in "${!recorded[@]}"; do
    if [ -z "${was[$path]:-}" ]; then
      fail "$path is a new entry in $exceptions: a file over $limit lines cannot be listed to get past the check"
    elif [ "${recorded[$path]}" -gt "${was[$path]}" ]; then
      fail "$path was listed at ${was[$path]} lines and is now listed at ${recorded[$path]}: an entry may only go down"
    fi
  done
fi

# generated says whether the file carries the marker Go tools put on the files they write.
generated() { head -n 20 "$1" | grep -Eq '^// Code generated .* DO NOT EDIT\.$'; }

for path in "${!recorded[@]}"; do
  [ -n "${is_tracked[$path]:-}" ] && [ -f "$path" ] || fail "$path is listed in $exceptions but is not a tracked Go file"
done

for path in "${files[@]}"; do
  [ -f "$path" ] || continue
  case "$path" in *.pb.go) generated "$path" && continue ;; esac
  size=$(wc -l <"$path")
  allowed="${recorded[$path]:-}"
  if [ -z "$allowed" ]; then
    [ "$size" -gt "$limit" ] && fail "$path has $size lines, over the $limit limit. Put new code in a new file (a feature adds its own wire_<area>.go)."
  elif [ "$size" -gt "$allowed" ]; then
    fail "$path has $size lines, more than the $allowed it is listed at. Move code into a new file instead of growing it."
  elif [ "$size" -le "$limit" ]; then
    fail "$path is $size lines now: remove its entry from $exceptions."
  elif [ "$size" -lt "$allowed" ]; then
    fail "$path shrank to $size lines: lower its entry in $exceptions from $allowed to $size so it cannot grow back."
  fi
done
exit "$status"
