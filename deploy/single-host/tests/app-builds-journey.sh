# Sourced by boot-smoke.sh with APPS=1, SITE_BUILDS=1 and APP_REGISTRY=1, after their journeys (EXC-677): a
# developer connects a GitHub repository to an app; the single host builds its image under the sandbox
# runtime, behind the build egress proxy, and provisioning pushes it to the registry of built images, into
# the app's own repository. Under gVisor the build is the repository's Dockerfile (BuildKit); without it,
# where a Dockerfile build is refused, Buildpacks. GitHub is the site builds' stand-in.
# The deploy the build asks for runs it: provisioning loads the image into the engine, unnamed, from blobs it
# checked against their digests, and the app runs it by the id the load reported; the engine never pulls from
# the registry, which stays internal. The journey opens the app at its host.
# Uses: c api json ok ko T PID PORT DOCKER TESTS W SITE_FAKES REGISTRY_ROOT APP_SANDBOX mirror_ref, and from
# apps-journey.sh APP_IMAGE deploys wait_deploy app_container open_app.

echo "== git builds of an app on a single host"
AB=https://studio.localhost:$PORT/api/projects/$PID/apps
# No command of its own: the built image's (busybox httpd, or the Node app's start) serves the fixture's text.
BUILT=$(api -X POST "$AB/" -d "{\"name\":\"built\",\"image\":\"$APP_IMAGE\",\"port\":8080,\"healthCheckPath\":\"/\",\"replicas\":1}" | json 'd["id"]')
[ -n "$BUILT" ] && ok "an app to build was created" || ko "app create for the build"

BJAR=$W/app-git-cookies
BURL=$(c -c "$BJAR" -H "Authorization: Bearer $T" -X POST "$AB/$BUILT/git/sign-in" | json 'd.get("url","")')
BSTATE=$(python3 -c 'import sys,urllib.parse as u;print(u.parse_qs(u.urlparse(sys.argv[1]).query).get("state",[""])[0])' "$BURL")
bcb=$(c -b "$BJAR" -o /dev/null -w '%{http_code}' "https://studio.localhost:$PORT/api/sites/github/callback?code=smoke-code&state=$BSTATE")
[ "$bcb" = 302 ] && ok "GitHub sign-in for the app came back to Studio" || ko "app sign-in callback: $bcb"

# The step that runs the repository's code: BuildKit, or the Buildpacks build phase.
# The Dockerfile's base is the mirror's in CI: the build pulls it through the egress proxy, unauthenticated.
app_builder=dockerfile; app_step=buildkit
[ "${APP_SANDBOX:-runsc}" = none ] && { app_builder=buildpacks; app_step=buildpacks; }
app_base=$(mirror_ref docker.io/library/busybox@sha256:bdf57e528e45e4433820e045b29b4597825a1c9e38353532d90a01445013f82e)
bcon=$(api -X PUT "$AB/$BUILT/git" -w ' %{http_code}' \
  -d "{\"repositoryId\":777,\"repository\":\"acme/site\",\"settings\":{\"branch\":\"main\",\"rootDir\":\"app\",\"builder\":\"$app_builder\",\"buildArgs\":{\"BASE\":\"$app_base\"}}}")
case "$bcon" in *" 200") ok "the repository was connected to the app ($app_builder)" ;; *) ko "app connect: ${bcon:0:400}" ;; esac

# Seen while it runs: the step that runs the repository's code, under the sandbox runtime, on the build's own network.
bst=; ABUILD=; app_runtime=
for i in $(seq 300); do
  BL=$(api "$AB/$BUILT/builds")
  ABUILD=$(echo "$BL" | json '(d if isinstance(d,list) else d.get("builds",[]))[0]["id"]')
  bst=$(echo "$BL" | json '(d if isinstance(d,list) else d.get("builds",[]))[0]["status"]')
  if [ -z "$app_runtime" ] && [ -n "$ABUILD" ]; then
    app_runtime=$($DOCKER inspect "excalibase-build-$ABUILD-$app_step" --format '{{.HostConfig.Runtime}} {{.HostConfig.NetworkMode}} {{.HostConfig.ReadonlyRootfs}}' 2>/dev/null)
  fi
  case "$bst" in SUCCEEDED|FAILED|CANCELLED) break ;; esac
  sleep 3
done
BDETAIL=$(api "$AB/$BUILT/builds/$ABUILD")
want_rt=${APP_SANDBOX:-runsc}
if [ "${app_runtime#* }" = "excalibase-net-build-$ABUILD true" ] && { [ "$want_rt" = none ] || [ "${app_runtime%% *}" = "$want_rt" ]; }; then
  ok "the app build's $app_step step ran under ${app_runtime%% *} (sandbox $want_rt), on the build's own network, read-only root"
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

# The deploy the build asks for names that image by digest, and runs it: loaded, unnamed, and run by its id.
BDEPLOY=$(deploys "$PID" "$BUILT" | json '(lambda x: "%s|%s|%s" % (x.get("status"), (x.get("spec") or {}).get("image") or x.get("image"), x.get("failureReason", "")))(d[0])')
case "$BDEPLOY" in *"registry.excalibase.internal/$PID/built@$DIGEST"*) ok "the build's deploy names the pushed image by digest" ;; *) ko "the build's deploy: ${BDEPLOY:0:400}; build $bst: ${BDETAIL:0:1500}" ;; esac
bdst=$(wait_deploy "$PID" "$BUILT")
[ "$bdst" = succeeded ] && ok "the build's deploy succeeded" || ko "the build's deploy ended '$bdst': $(deploys "$PID" "$BUILT" | head -c 600)"
bc=$(app_container "$BUILT")
bimg=$($DOCKER inspect "$bc" --format '{{.Config.Image}} {{.HostConfig.Runtime}} {{.HostConfig.Privileged}}' 2>/dev/null)
# By id, unprivileged, under the sandbox runtime as every app (none: the engine's default).
by_id=; case "$bimg" in sha256:*" false") by_id=1 ;; esac
if [ -n "$by_id" ] && { [ "$want_rt" = none ] || [ "${bimg#* }" = "$want_rt false" ]; }; then
  ok "the app runs the built image by its id ($bimg)"
else
  ko "the built app's container: '$bimg'"
fi
named=$($DOCKER image ls --format '{{.Repository}}' | grep -c 'registry.excalibase.internal\|app-registry')
[ "$named" = 0 ] && ok "the engine holds no image under the registry's name" || ko "$named images carry the registry's name"
BHOST=$(deploys "$PID" "$BUILT" | json 'd[0]["spec"]["url"].split("//")[1]' | tr -d '\r')
bbody=""
for _ in $(seq 20); do bbody=$(open_app "$BHOST"); [ "$bbody" = "built from git on a single host" ] && break; sleep 2; done
[ "$bbody" = "built from git on a single host" ] && ok "the built app answers at $BHOST through the edge" || ko "the built app at '$BHOST' answered '${bbody:0:200}'"

left=$($DOCKER ps -aq --filter "label=excalibase.build=$ABUILD" | wc -l)
[ "$left" = 0 ] && ok "the app build's containers are gone" || ko "$left app build containers left"
$DOCKER volume ls -q | grep -q "build-$ABUILD" && ko "the app build's work volume is left" || ok "the app build's work volume is gone"
echo "$BDETAIL" | grep -q 'ghs_smoke_clone' && ko "the clone token reached the app build log" || ok "the clone token is not in the app build log"
spooled=$($DOCKER exec excalibase-provisioning sh -c 'ls -A "$APP_BUILD_SPOOL_PATH" | wc -l' 2>&1)
[ "$spooled" = 0 ] && ok "the publish left nothing on its spool" || ko "the app build spool holds: $spooled"

# A pull request of the same repository gets a preview of the app (EXC-660), when previews are on.
[ -n "${APP_PREVIEWS:-}" ] && . "$TESTS/app-previews-journey.sh"

adel=$(api -X DELETE "$AB/$BUILT/" -d '{"confirmDeleteDisk":true}' -o /dev/null -w '%{http_code}')
case "$adel" in 2*) ok "the built app was deleted" ;; *) ko "delete of the built app answered $adel" ;; esac
# The loaded image has no name, so nothing else uses it: the journey removes it by id.
[ -n "$by_id" ] && $DOCKER image rm "${bimg%% *}" >/dev/null 2>&1
