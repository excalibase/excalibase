#!/usr/bin/env bash
# Phase 1 of the Release workflow (EXC-1093): resolve every source digest and prove every target tag is absent,
# before anything is scanned, signed or tagged, so a refusal never leaves a half-released version.
# Usage: release-plan.sh PLAN_FILE     writes one "repository sha256:<digest> tag..." line per image, as
# sign-release-images.sh and the create phase read it.
# Environment (the workflow's inputs): VERSION, SOURCE_TAG, SERVICES (comma list), TAGS (space list),
# MOVE_MAJOR_LATEST, CARRY_FROM (optional).
# CARRY_FROM names the previous complete release. Every release image that SERVICES does not name is promoted from
# <repository>:<CARRY_FROM> to the same tags, so one dispatch yields the full set the chart and the single-host
# bundle name (a patch no longer needs a second dispatch for the unpatched images). Empty means no carry.
# The native and one-database engine images move only when excalibase-graphql is named in SERVICES.
# INSPECT stands in for scripts/inspect-digest.sh (exit 0 found, 3 missing, anything else a registry error).
set -eu
plan="${1:?plan file required}"
here="$(cd "$(dirname "$0")" && pwd)"
inspect="${INSPECT:-$here/inspect-digest.sh}"
version="${VERSION:?VERSION required}"
source_tag="${SOURCE_TAG:?SOURCE_TAG required}"
tags="${TAGS:?TAGS required}"
move_major_latest="${MOVE_MAJOR_LATEST:-true}"
carry_from="${CARRY_FROM:-}"
services=$(printf '%s' "${SERVICES:?SERVICES required}" | tr ',' ' ')
summary_file="${GITHUB_STEP_SUMMARY:-/dev/null}"
# The six images the chart and the single-host bundle name.
release_images="provisioning studio excalibase-auth excalibase-graphql excalibase-watcher-go deno-runtime"

if [ -n "$carry_from" ] && ! printf '%s' "$carry_from" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$'; then
  echo "::error::carry_from must be a released MAJOR.MINOR.PATCH, got '$carry_from'"
  exit 1
fi
: > "$plan"

for service in $services; do
  repository="excalibase/$service"
  status=0; "$inspect" "$repository:$version" >/dev/null || status=$?
  case "$status" in
    0) echo "::error::$repository:$version already exists; cut a new version instead"; exit 1 ;;
    3) ;;
    *) echo "::error::could not check $repository:$version"; exit 1 ;;
  esac
  status=0; digest=$("$inspect" "$repository:$source_tag") || status=$?
  if [ "$status" -ne 0 ]; then
    echo "::error::could not resolve $repository:$source_tag (status $status)"
    exit 1
  fi
  echo "$repository $digest $tags" >> "$plan"

  if [ "$service" = "excalibase-graphql" ]; then
    status=0; native=$("$inspect" "$repository:$source_tag-native") || status=$?
    case "$status" in
      0)
        native_tags=$(bash scripts/release-native-tags.sh "$version" "$move_major_latest")
        first=${native_tags%% *}
        status=0; "$inspect" "$repository:$first" >/dev/null || status=$?
        case "$status" in
          0) echo "::error::$repository:$first already exists; cut a new version instead"; exit 1 ;;
          3) ;;
          *) echo "::error::could not check $repository:$first"; exit 1 ;;
        esac
        echo "$repository $native $native_tags" >> "$plan"
        ;;
      3)
        echo "::notice::$repository:$source_tag-native does not exist (engine build without a native image); native not released for $version"
        echo "Native image: skipped, $repository:$source_tag-native does not exist" >> "$summary_file"
        ;;
      *) echo "::error::could not check $repository:$source_tag-native"; exit 1 ;;
    esac

    # The one-database engine images (EXC-799) are promoted the same way, each from the same commit's
    # <source_tag>-<variant>. All four go together or none do: a release with only some of them would
    # leave a user of the missing one on the previous version. A source tag from before the images
    # existed has none, and that is skipped with a notice, unless this major.minor has released a
    # slim image before, or the source has some of them: then a missing variant is an error.
    # Any other registry error fails the job.
    variants="postgres mysql postgres-native mysql-native"
    present=""; found=""; missing=""; released_before=""
    minor_line="${version%%.*}.$(printf '%s' "${version#*.}" | cut -d. -f1)"
    for variant in $variants; do
      status=0; slim=$("$inspect" "$repository:$source_tag-$variant") || status=$?
      case "$status" in
        0) present="$present $variant"; found="$found$variant=$slim"$'\n' ;;
        3) missing="$missing $variant" ;;
        *) echo "::error::could not check $repository:$source_tag-$variant"; exit 1 ;;
      esac
      status=0; "$inspect" "$repository:$minor_line-$variant" >/dev/null || status=$?
      case "$status" in
        0) released_before="$released_before $variant" ;;
        3) ;;
        *) echo "::error::could not check $repository:$minor_line-$variant"; exit 1 ;;
      esac
    done
    if [ -n "$present$released_before" ] && [ -n "$missing" ]; then
      echo "::error::$repository:$source_tag lacks the one-database image(s)${missing}, but they are released for this version line (source has:${present:- none}; $minor_line has:${released_before:- none}). Release all four or none."
      exit 1
    fi
    if [ -z "$present" ]; then
      echo "::notice::$repository:$source_tag has no one-database images (engine build without them); not released for $version"
      echo "One-database images: skipped, $repository:$source_tag-* do not exist" >> "$summary_file"
    else
      for variant in $present; do
        slim_tags=$(bash scripts/release-slim-tags.sh "$version" "$variant" "$move_major_latest")
        first=${slim_tags%% *}
        status=0; "$inspect" "$repository:$first" >/dev/null || status=$?
        case "$status" in
          0) echo "::error::$repository:$first already exists; cut a new version instead"; exit 1 ;;
          3) ;;
          *) echo "::error::could not check $repository:$first"; exit 1 ;;
        esac
        slim_digest=$(printf '%s' "$found" | sed -n "s/^$variant=//p")
        echo "$repository $slim_digest $slim_tags" >> "$plan"
      done
    fi
  fi
done
# Phase 1a: the images no one named come from the previous complete release, at the same digest.
if [ -n "$carry_from" ]; then
  for service in $release_images; do
    case " $services " in *" $service "*) continue ;; esac
    repository="excalibase/$service"
    status=0; "$inspect" "$repository:$version" >/dev/null || status=$?
    case "$status" in
      0) echo "::error::$repository:$version already exists; cut a new version instead"; exit 1 ;;
      3) ;;
      *) echo "::error::could not check $repository:$version"; exit 1 ;;
    esac
    status=0; digest=$("$inspect" "$repository:$carry_from") || status=$?
    if [ "$status" -ne 0 ]; then
      echo "::error::could not resolve $repository:$carry_from to carry into $version (status $status)"
      exit 1
    fi
    echo "$repository $digest $tags" >> "$plan"
    echo "Carried: $repository:$carry_from into $version" >> "$summary_file"
  done
fi
