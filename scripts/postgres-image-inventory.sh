#!/usr/bin/env bash
# Prints what a Postgres image carries that must not change on a security rebuild:
# the server version, every extension (name + default_version) and the packages that
# provide them. Usage: inventory.sh IMAGE
set -eu
image=$1
docker run --rm --user 0 --entrypoint sh "$image" -c '
  . /etc/os-release; echo "os: $PRETTY_NAME"
  echo "server: $(postgres --version)"
  echo "## extensions (control file: default_version)"
  for f in $(ls /usr/share/postgresql/*/extension/*.control | sort); do
    printf "%s %s\n" "$(basename "$f" .control)" "$(sed -n "s/^default_version *= *.\(.*\)./\1/p" "$f")"
  done
  echo "## packages (name version)"
  dpkg-query -W -f="\${Package} \${Version}\n" | grep -E "^(postgresql|libpq|pgdg|postgis|libgeos|libproj|libgdal|libsfcgal|libjson-c|libprotobuf-c|barman|pgaudit|pgvector|pg-)" | sort
'
