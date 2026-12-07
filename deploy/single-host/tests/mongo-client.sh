# Sourced by documentdb-journey.sh: a Mongo client on the host, as a customer runs one.
# Needs: DOCKER MONGO_IMAGE.

# mongo_shell <port> <ca certificate> <user> <password> <script>: mongosh on the host's network,
# verifying the gateway against that CA.
mongo_shell() {
  $DOCKER run --rm --network host -e CA="$2" -e MUSER="$3" -e MPASS="$4" --entrypoint bash "$MONGO_IMAGE" -c \
    'ca=${TMPDIR:-/tmp}/ca.crt; printf "%s" "$CA" > "$ca" && mongosh --quiet --host 127.0.0.1 --port '"$1"' --tls --tlsCAFile "$ca" \
       --authenticationMechanism SCRAM-SHA-256 --username="$MUSER" --password="$MPASS" --eval "$0"' "$5" 2>&1
}
