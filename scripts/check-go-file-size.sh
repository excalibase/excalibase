#!/usr/bin/env bash
# Fails a change that makes a Go file longer than 800 lines (EXC-903). The files that were already
# longer are listed in go-file-size-exceptions.txt as "<lines> <path>": they may only shrink, and a
# file that shrinks should have its recorded size lowered so it cannot grow back.
# Run from the repository root; the first argument overrides the exceptions file.
set -uo pipefail
limit=800
exceptions="${1:-$(cd "$(dirname "$0")" && pwd)/go-file-size-exceptions.txt}"

declare -A recorded=()
while IFS= read -r line || [ -n "$line" ]; do
  [ -z "$line" ] && continue
  if ! [[ "$line" =~ ^([0-9]+)\ ([^[:space:]]+)$ ]]; then
    echo "::error::$exceptions: not '<lines> <path>': $line"
    exit 1
  fi
  recorded["${BASH_REMATCH[2]}"]="${BASH_REMATCH[1]}"
done <"$exceptions"

status=0
while IFS= read -r file; do
  case "$file" in *.pb.go) continue ;; esac
  [ -f "$file" ] || continue
  size=$(wc -l <"$file")
  [ "$size" -le "$limit" ] && [ -z "${recorded[$file]:-}" ] && continue
  allowed="${recorded[$file]:-$limit}"
  if [ "$size" -gt "$allowed" ]; then
    if [ -n "${recorded[$file]:-}" ]; then
      echo "::error file=$file::$file has $size lines, more than the $allowed it was listed at. Move code into a new file instead of growing it."
    else
      echo "::error file=$file::$file has $size lines, over the $limit limit. Put new code in a new file (a feature adds its own wire_<area>.go)."
    fi
    status=1
  elif [ "$size" -lt "$allowed" ]; then
    echo "::notice file=$file::$file shrank to $size lines: lower its entry in go-file-size-exceptions.txt (now $allowed) so it cannot grow back, or remove it once it is $limit or less."
  fi
done < <(git ls-files '*.go')
exit "$status"
