# Releasing

Images are built once, tested as built, then retagged. Nothing is rebuilt for a
release.

| Tag | Made by | Meaning |
|---|---|---|
| `main`, `main-<sha7>` | `cd.yml`, after CI passes on `main` | trunk |
| `release-1.7`, `release-1.7-<sha7>` | `cd.yml`, after CI passes on `release/1.7` | a release branch; `release-1.7` floats, `-<sha7>` does not |
| `1.7.1`, `1.7`, `1`, `latest` | `release.yml` (retag) | a release; `latest` only for a non-prerelease |

`cd.yml` never writes a version tag or `latest`, and a release branch never
touches a `main` tag.

Rules that keep this safe:

- To retry a failed CD run use **Re-run failed jobs**, not Re-run all jobs: the
  guard below refuses images that were already pushed.
- `release-<major>.<minor>-<sha7>` is written once. CD refuses to push over an
  existing one (`scripts/guard-release-tag.sh`), so a re-run cannot replace a
  tested image with an untested digest. `main-<sha7>` is not guarded and can be
  overwritten by a re-run, as before.
- The floating `release-1.7` (and `main`) moves only while the built commit is
  still the branch tip, so a late run cannot move it backwards.

## Pinned base images

Base images in the Dockerfiles are pinned by digest, so a patched upstream image is not picked up by itself. Before a
release, run `python3 scripts/image_digests.py --write`: it moves each pinned digest in the Dockerfiles and in the mirror list
(`deploy/ci/mirror-images.txt`) to what its tag points to now, with any other tracked file that holds the same pin (a Go test constant), and nothing else. Then run the **Mirror images** workflow so the mirror holds the new
digests before the PR merges. A nightly job runs `--check` and fails when a pin has been behind its tag for more than 14 days or the registry
cannot be read; it never writes or opens a PR.

## Patch release (for example 1.7.1)

1. **Cut the branch** once per minor, from the last release tag, in each repo
   that needs a fix: `git switch -c release/1.7 v1.7.0 && git push origin release/1.7`.
   The name must be `release/<major>.<minor>` without leading zeros; any other
   `release/*` name is refused by CD.
2. **Bring CI and CD to the branch**, through a pull request into it (the
   `release/**` ruleset requires one). A push runs the `ci.yml` of the branch it
   lands on, so a `release/*` branch cut before #549, or from a tag older than
   it, gets no CI and no CD until it carries the new files. Copy these from
   `main`: `.github/workflows/ci.yml`, `.github/workflows/cd.yml`,
   `.github/workflows/release.yml`, `scripts/guard-release-tag.sh`,
   `scripts/release-tags.sh`, `scripts/release-native-tags.sh`,
   `scripts/release-slim-tags.sh`, `scripts/release-plan.sh`,
   `scripts/check-release-bundle.sh`, `scripts/check-chart-published.sh`,
   `scripts/bump-bundle-tag.sh`, `scripts/inspect-digest.sh`,
   `tests/cd-plan-test.sh`, `tests/cd-guard-test.sh`,
   `tests/release-tags-test.sh`, `tests/release-native-tags-test.sh`,
   `tests/release-slim-tags-test.sh`, `tests/release-plan-test.sh` and
   `tests/release-bundle-test.sh`.
   Check that CI is green on that PR before cherry-picking. Once per branch.
3. **Cherry-pick** the fixes, merged to `main` first, as pull requests into
   `release/1.7` (CI runs on them). Then, in a pull request into the branch, run
   `bash scripts/bump-bundle-tag.sh 1.7.1`: it rewrites every `${TAG:-x.y.z}` default in
   `deploy/single-host/compose*.yaml` and the number in `docs/deployment/docker-local.md`.
   Always do this, whether or not the bundle changed: the bundle people clone is the tagged
   commit, and nothing else moves its default.
4. **CD builds the release images.** The push to `release/1.7` runs CI, then
   `cd.yml` publishes `excalibase/provisioning`, `studio` and `deno-runtime`
   as `release-1.7-<sha7>`, Trivy-scanned before the push. `main` can be any
   distance ahead. Images owned by other repos (engine, auth, watcher) are
   built by their own CD; see the note at the end.
5. **Gate it.** In `excalibase-service`, dispatch *AIO E2E (k3d)* **from the
   matching `release-chart-<x.y.z>` branch** (for example `release-chart-1.7.1`),
   not from `main`: the run installs the chart of the ref it is dispatched from,
   and the gate must test the chart that ships. Cut it from the previous
   chart branch or release tag (`git switch -c release-chart-1.7.1 release-chart-1.7.0`),
   apply the chart change, and bring the dispatch inputs from
   excalibase-service#214 onto it (`aio-e2e.yml` and `aio-e2e/lib/resolve-images.*`). Set
   `tag=release-1.7-<sha7>`, and per-image overrides (`provisioning`, `studio`,
   `graphql`, `auth`, `watcher`, `deno`) for any image not built from the
   branch, for example `graphql=excalibase/excalibase-graphql:1.7.0@sha256:...`.
   No throwaway branch is needed. Wait for green.
6. **Retag, once.** Dispatch *Release* **from `main`** (it only retags by `source_tag`,
   so the branch's own `release.yml`, which may predate `move_major_latest`, is
   never used) with `version=1.7.1`, `source_tag=release-1.7-<sha7>`,
   `services=provisioning,studio,deno-runtime` (the images built from the branch) and
   `carry_from=1.7.0` (the previous complete release). It resolves the tested digest, scans
   it, and adds `1.7.1`, `1.7`, `1` and `latest`; every image that is not named in `services`
   (engine, auth, watcher) is promoted from `:1.7.0` to the same tags in the same run, signed
   and scanned with the rest. Use the same refs the gate installed in step 5. When 1.7 is
   **not** the newest minor (1.8.0 already shipped), set `move_major_latest=false`: only
   `1.7.1` and `1.7` move, so `1` and `latest` stay on 1.8. A full build (every image named in
   `services`) leaves `carry_from` empty. The native and one-database engine images move only
   when `excalibase-graphql` is named in `services`.
7. **Check the images and the bundle, before the git tag.** Dispatch *Release verify*
   (`release-verify.yml`) with `version=1.7.1` and `ref=release/1.7`. It fails unless every
   `${TAG:-x.y.z}` default in the bundle and the number in `docker-local.md` say `1.7.1`, and all
   six images (`provisioning`, `studio`, `excalibase-auth`, `excalibase-graphql`,
   `excalibase-watcher-go`, `deno-runtime`) exist at `1.7.1`. Only when it is green, tag
   `v1.7.1` on the branch.
8. **Chart.** In `excalibase-service`, publish the GitHub release `v1.7.1`;
   `chart-release.yml` packages the chart with every image at `1.7.1`
   (`scripts/package-chart.sh` in that repo). Then dispatch *Release verify* again with
   `check_chart=true`; it waits up to 20 minutes for the Helm index to list `1.7.1`.
   Publish the GitHub release in this repository last, only after that is green.
9. **Upgrade production.** Follow
   [section 4.1 of the production runbook](deployment/production-k8s-runbook.md)
   (`helm upgrade` re-runs the idempotent bootstrap Job); the runbook's example
   shows `main-<sha>` tags, so use the `1.7.1` digests the gate installed
   instead. Production runs the release branch's images, not `main`.

Engine (`excalibase-graphql`) and auth have their own CD, which is still
main-only. Until they publish `release-<major>.<minor>-<sha7>` too, a patch to
those images needs their CD extended the same way; unpatched ones are carried
by `carry_from` in step 6.

## A release is complete when *Release verify* is green

Not when the images are tagged and not when the git tag exists. *Release verify* is the one check that the bundle,
the six images and the chart agree. Its run is also started by a published GitHub release, as a notice: it does
not stop a tag, so the written order above (verify, then tag, then publish) is the gate.

Why it exists: v1.10.1 shipped with only `provisioning` and `studio` retagged (the old step 7, a second dispatch
for the unpatched images, was skipped), so `excalibase-auth:1.10.1` and `excalibase-graphql:1.10.1` do not exist
and the chart `1.10.1` was never published. 1.11.0 stopped the same way, its engine and auth retag failing on
cosign "no signatures found". Every tag from v1.9.0 to v1.10.1 also carries a bundle whose `${TAG:-x.y.z}`
default was never bumped from `1.8.3`, so a clone of those tags pulls a version that cannot boot. Tags never
move; a reader on one of them sets `TAG=<version>` in `.env`. `1.10.0` is the newest version whose images and
chart all exist.

## One-database engine images

When `excalibase-graphql` is released, *Release* also promotes its one-database images
(`<source_tag>-postgres`, `-mysql`, `-postgres-native`, `-mysql-native`) to `<version>-<variant>`. All four go
together or none do. A source tag that has none of them, from before they existed, is skipped with a notice,
unless this major.minor released them before: then a missing one fails the release. The native ones are built
nightly by the engine's *Slim Native Images* workflow, so before a release run it for the commit to release
(Run workflow, `sha=<full sha>`) and wait for green.

## Signatures and SBOMs (EXC-332)

The release signs each image it promotes by digest, keylessly: the signing identity is the release job's own GitHub
OIDC token, so there is no key or secret to keep. It then attaches the image's SBOM (SPDX, made by Trivy from the
registry image) as a signed attestation, and checks both before going on. This runs before any tag moves, so a failed
signature stops the release. The script refuses to sign from anything but `release.yml` on `main`, which is where
*Release* is dispatched from (step 6). Only the images in `scripts/signable-images.txt` are signed: signing writes the
repository, workflow and commit to Sigstore's public log, so an image built from a private repository must never be listed.

**Where the signature lives.** cosign 3 writes a Sigstore bundle as an OCI referrer: a manifest whose `subject` is the
image digest and whose artifact type is `application/vnd.dev.sigstore.bundle.v0.3+json`, one for the signature and one
for the SBOM attestation. It does not write `.sig` or `.att` tags. A registry that serves the Referrers API lists them
there; one that does not (checked on a plain `registry:2`) gets the fallback tag `sha256-<image digest hex>`, an index of
the referrers, which is the one extra tag you will see in the Docker Hub repository. `cosign verify` and
`cosign verify-attestation` read that form and fall back to the old `.sig` tags only when no bundle exists.

**What the SBOM covers.** The linux/amd64 image. Every released image is single-platform amd64 (BuildKit adds an
attestation manifest to the index, which is not a platform). The script refuses an image whose index has a second real
platform, so adding arm64 means adding one SBOM per platform first.

Check an image you pulled by its digest (the identity is exact, not a pattern):

```bash
cosign verify docker.io/excalibase/provisioning@sha256:<digest> \
  --certificate-identity https://github.com/excalibase/excalibase/.github/workflows/release.yml@refs/heads/main \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
cosign verify-attestation --type spdxjson docker.io/excalibase/provisioning@sha256:<digest> \
  --certificate-identity https://github.com/excalibase/excalibase/.github/workflows/release.yml@refs/heads/main \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

**What is proven and what is not.** Proven locally against a throwaway registry and a local key pair, with the same cosign
(v3.1.5): bundles are written as referrers, with the fallback tag where the Referrers API is absent, and both verify
commands read them. Not proven until the first release candidate (for example `1.9.1-rc.1`): the keyless certificate
and its identity from GitHub's OIDC token, the Sigstore log entries, and Docker Hub's own handling of the referrers
(API or fallback tag). A failure there stops the release before any tag moves.
