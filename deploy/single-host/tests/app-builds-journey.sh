# Sourced by boot-smoke.sh with APPS=1, SITE_BUILDS=1 and APP_REGISTRY=1, after their journeys (EXC-677): a
# developer connects a GitHub repository to an app; the single host builds its image under the sandbox
# runtime, behind the build egress proxy, and provisioning pushes it to the registry of built images, into
# the app's own repository. Under gVisor the build is the repository's Dockerfile (BuildKit); without it,
# where a Dockerfile build is refused, Buildpacks. GitHub is the site builds' stand-in.
# Running the built image is the next step (EXC-660): the engine cannot pull from the registry, which stays
# internal, so the deploy this build asks for fails on its pull and the journey says so.
# Uses: c api json ok ko T PID PORT DOCKER TESTS W SITE_FAKES REGISTRY_ROOT APP_SANDBOX app_spec mirror_ref.

echo "== git builds of an app on a single host"
AB=https://studio.localhost:$PORT/api/projects/$PID/apps
BUILT=$(api -X POST "$AB/" -d "$(app_spec built zero)" | json 'd["id"]')
[ -n "$BUILT" ] && ok "an app to build was created" || ko "app create for the build"

BJAR=$W/app-git-cookies
BURL=$(c -c "$BJAR" -H "Authorization: Bearer $T" -X POST "$AB/$BUILT/git/sign-in" | json 'd.get("url","")')
BSTATE=$(python3 -c 'import sys,urllib.parse as u;print(u.parse_qs(u.urlparse(sys.argv[1]).query).get("state",[""])[0])' "$BURL")
bcb=$(c -b "$BJAR" -o /dev/null -w '%{http_code}' "https://studio.localhost:$PORT/api/sites/github/callback?code=smoke-code&state=$BSTATE")
[ "$bcb" = 302 ] && ok "GitHub sign-in for the app came back to Studio" || ko "app sign-in callback: $bcb"

app_builder=dockerfile
[ "${APP_SANDBOX:-runsc}" = none ] && app_builder=buildpacks
bcon=$(api -X PUT "$AB/$BUILT/git" -w ' %{http_code}' \
  -d "{\"repositoryId\":777,\"repository\":\"acme/site\",\"settings\":{\"branch\":\"main\",\"rootDir\":\"app\",\"builder\":\"$app_builder\"}}")
case "$bcon" in *" 200") ok "the repository was connected to the app ($app_builder)" ;; *) ko "app connect: ${bcon:0:400}" ;; esac

# Seen while it runs: every step under the sandbox runtime, on the build's own network.
bst=; ABUILD=; app_runtime=
for i in $(seq 300); do
  BL=$(api "$AB/$BUILT/builds")
  ABUILD=$(echo "$BL" | json '(d if isinstance(d,list) else d.get("builds",[]))[0]["id"]')
  bst=$(echo "$BL" | json '(d if isinstance(d,list) else d.get("builds",[]))[0]["status"]')
  if [ -z "$app_runtime" ] && [ -n "$ABUILD" ]; then
    step=$($DOCKER ps -a --filter "label=excalibase.build=$ABUILD" --filter label=excalibase.component=app-build --format '{{.Names}}' | head -1)
    [ -n "$step" ] && app_runtime=$($DOCKER inspect "$step" --format '{{.HostConfig.Runtime}} {{.HostConfig.NetworkMode}} {{.HostConfig.ReadonlyRootfs}}' 2>/dev/null)
  fi
  case "$bst" in SUCCEEDED|FAILED|CANCELLED) break ;; esac
  sleep 3
done
BDETAIL=$(api "$AB/$BUILT/builds/$ABUILD")
want_rt=${APP_SANDBOX:-runsc}
if [ "${app_runtime#* }" = "excalibase-net-build-$ABUILD true" ] && { [ "$want_rt" = none ] || [ "${app_runtime%% *}" = "$want_rt" ]; }; then
  ok "the app build's steps ran under ${app_runtime%% *} (sandbox $want_rt), on the build's own network, read-only root"
else
  ko "app build step: '${app_runtime:-never seen}'"
fi

# The image is in the registry, in the app's own repository, on the capped disk.
pushed=$($DOCKER run --rm --network none -v "$REGISTRY_ROOT:/d:ro" "$(mirror_ref docker.io/library/alpine:3.20@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc)" \
  sh -c "cat /d/store/$PID/built/index.json 2>/dev/null" 2>&1)
DIGEST=$(echo "$pushed" | json '[m["digest"] for m in d.get("manifests",[])][0]')
case "$DIGEST" in sha256:*) ok "the built image is in the registry, in the app's own repository ($DIGEST)" ;; *) ko "no image under $PID/built in the registry: ${pushed:0:300}; build $bst: ${BDETAIL:0:2000}" ;; esac
others=$($DOCKER run --rm --network none -v "$REGISTRY_ROOT:/d:ro" "$(mirror_ref docker.io/library/alpine:3.20@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc)" \
  sh -c "ls /d/store/$PID 2>/dev/null | tr '\n' ' '" 2>&1)
[ "$others" = "built " ] && ok "the project's registry space holds that repository alone" || ko "the project's repositories: '$others'"

# The deploy the build asks for names that image by digest. The engine cannot pull it yet (EXC-660).
BDEPLOY=$(deploys "$PID" "$BUILT" | json '(lambda x: "%s|%s|%s" % (x.get("status"), (x.get("spec") or {}).get("image") or x.get("image"), x.get("failureReason", "")))(d[0])')
case "$BDEPLOY" in *"registry.excalibase.internal/$PID/built@$DIGEST"*) ok "the build's deploy names the pushed image by digest" ;; *) ko "the build's deploy: ${BDEPLOY:0:400}; build $bst: ${BDETAIL:0:1500}" ;; esac
case "$bst|$BDEPLOY" in
  SUCCEEDED\|succeeded*) ko "the built image ran, which this host cannot do yet: update this journey (EXC-660)" ;;
  *) echo "info: the build ended $bst and its deploy '${BDEPLOY%%|*}': the engine cannot pull from the internal registry until built images are loaded into it (EXC-660)" ;;
esac

left=$($DOCKER ps -aq --filter "label=excalibase.build=$ABUILD" | wc -l)
[ "$left" = 0 ] && ok "the app build's containers are gone" || ko "$left app build containers left"
$DOCKER volume ls -q | grep -q "build-$ABUILD" && ko "the app build's work volume is left" || ok "the app build's work volume is gone"
echo "$BDETAIL" | grep -q 'ghs_smoke_clone' && ko "the clone token reached the app build log" || ok "the clone token is not in the app build log"
spooled=$($DOCKER exec excalibase-provisioning sh -c 'ls -A "$APP_BUILD_SPOOL_PATH" | wc -l' 2>&1)
[ "$spooled" = 0 ] && ok "the publish left nothing on its spool" || ko "the app build spool holds: $spooled"

# The app's own image still runs: a failed pull of the built one took nothing down.
adel=$(api -X DELETE "$AB/$BUILT" -o /dev/null -w '%{http_code}')
case "$adel" in 2*) ok "the built app was deleted" ;; *) ko "delete of the built app answered $adel" ;; esac
