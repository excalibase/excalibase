#!/bin/bash
# mongo-client.sh against a stand-in engine and a mongosh that reads its command line as the real one
# does: a generated password may start with "-", and must still be taken as the password.
#
#   sh deploy/single-host/tests/mongo-client-test.sh
[ -n "${BASH_VERSION:-}" ] || exec bash "$0" "$@"
set -uo pipefail

DIR=$(cd "$(dirname "$0")" && pwd)
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
failed=0
fail() { echo "FAIL: $*" >&2; failed=1; }

mkdir "$WORK/bin"
# mongosh's reading of its options: a value that starts with "-" is not taken as the value of the option
# before it, and is then an option nobody knows (mongosh 2: "unrecognized option"). --name=value is.
cat > "$WORK/bin/mongosh" <<'FAKE'
#!/bin/bash
user= password= script=
while [ $# -gt 0 ]; do
  case $1 in
    --quiet|--tls) ;;
    --password=*) password=${1#--password=} ;;
    --username=*) user=${1#--username=} ;;
    --host|--port|--tlsCAFile|--authenticationMechanism|--eval|-u|--username|-p|--password)
      case ${2:-} in
        -*) ;;
        *) case $1 in -u|--username) user=$2 ;; -p|--password) password=$2 ;; --eval) script=$2 ;; esac; shift ;;
      esac ;;
    *) echo "MongoshUnimplementedError: [COMMON-10001] Error parsing command line: unrecognized option: $1"; exit 1 ;;
  esac
  shift
done
echo "user=$user password=$password script=$script"
FAKE
# The engine: "run ... -e NAME=value ... --entrypoint bash <image> -c <script> <argument>" runs the script
# with those variables, its files under the test's directory.
cat > "$WORK/bin/engine" <<FAKE
#!/bin/bash
while [ \$# -gt 0 ]; do
  case \$1 in
    -e) export "\$2"; shift ;;
    -c) TMPDIR="$WORK" PATH="$WORK/bin:\$PATH" exec bash -c "\$2" "\$3" ;;
  esac
  shift
done
exit 125
FAKE
chmod +x "$WORK/bin/"*

DOCKER=$WORK/bin/engine
MONGO_IMAGE=stub/mongo:never-published
# shellcheck disable=SC1091
. "$DIR/mongo-client.sh"

out=$(mongo_shell 30017 "the ca" reporting plainSecret1 'print(1)')
[ "$out" = "user=reporting password=plainSecret1 script=print(1)" ] || fail "a plain password: $out"
[ "$(cat "$WORK/ca.crt")" = "the ca" ] || fail "the CA was not written for mongosh"

for password in -dashFirstPassword1 --eval _under-score-; do
  out=$(mongo_shell 30017 "the ca" reporting "$password" 'print(1)')
  [ "$out" = "user=reporting password=$password script=print(1)" ] || fail "a password of '$password' is not taken as the password: $out"
done

[ "$failed" = 0 ] && echo "mongo-client: ok"
exit "$failed"
