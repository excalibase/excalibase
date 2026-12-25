# Vendor @excalibase/server into the Deno runtime image.
#
# The library (`@excalibase/server`) is never published to npm. Its source is
# vendored in this repo at `deno-server/lib/excalibase-server/` (it used to
# live in a sibling clone that CI could not fetch), and is built INSIDE this
# image so the resulting ESM dist lands where `deno.json`'s import map points
# (`./vendor/excalibase-server/index.mjs`). No host mount, no external
# publish step, reproducible from this directory alone.
#
# Build context: `deno-server/` (this directory). CD builds it as
#   docker build -f deno-server/Dockerfile deno-server
# and publishes `excalibase/deno-runtime` — the image the platform-aio chart
# and provisioning's DENO_RUNTIME_IMAGE reference.
#
# In-container layout:
#   /app/deno.json                              (Deno config + import map)
#   /app/vendor/excalibase-server/index.mjs     (vendored lib dist)
#   /app/server.ts                              (runtime entrypoint)
#   /app/runtime/*.ts                           (runtime modules)

# ─── Stage 1 — Build the vendored lib (Node) ────────────────────────────
#
# The lib uses tsup; the build emits dist/index.mjs which is what the
# import map references. We tag the stage `lib-build` so a downstream
# `COPY --from=lib-build` can grab just the dist without dragging
# node_modules into the final image.
# EXC-881: CI builds from the mirror of Docker Hub (--build-arg HUB_MIRROR=ghcr.io/excalibase/mirror/); empty pulls Docker Hub.
ARG HUB_MIRROR=
FROM ${HUB_MIRROR}node:20-alpine@sha256:fb4cd12c85ee03686f6af5362a0b0d56d50c58a04632e6c0fb8363f609372293 AS lib-build

WORKDIR /lib

COPY lib/excalibase-server/ ./
RUN --mount=type=cache,target=/root/.npm \
    npm ci --ignore-scripts --no-audit --no-fund && \
    npm run build && \
    rm -rf node_modules src test

# ─── Stage 2 — Final Deno runtime image ─────────────────────────────────
FROM ${HUB_MIRROR}denoland/deno:alpine-2.9.8@sha256:75749604f68aea01d39bead15fd1c86343639e44eb8c58ab051da8a924799d01

WORKDIR /app

# Pull latest Alpine security patches (openssl/libcrypto3/libssl3 ship CVE
# fixes on a faster cadence than the deno base) AND chown /app to the
# pre-existing non-root `deno` user from the base image — merged into a
# single RUN to keep the layer count down (Sonar docker:S7031).
RUN apk update --no-cache && \
    apk upgrade --no-cache --available openssl libcrypto3 libssl3 musl musl-utils ca-certificates ssl_client && \
    rm -rf /var/cache/apk/* && \
    mkdir -p /app/vendor/excalibase-server && \
    chown -R deno:deno /app

# Bring in the vendored library dist. The import map in deno.json points
# `npm:@excalibase/server@X.Y.Z` at this exact path. If a downstream consumer
# overrides via volume mount (compose), this COPY is still safe — the mount
# supersedes the layer at runtime.
COPY --from=lib-build --chown=deno:deno /lib/dist/index.mjs ./vendor/excalibase-server/index.mjs

# Deno config + import map. MUST live next to server.ts so `deno run`
# (cwd=/app) auto-discovers it without `--config`. The worker subprocess
# inherits the parent process's resolved import map.
COPY --chown=deno:deno deno.json .

COPY --chown=deno:deno server.ts .
COPY --chown=deno:deno runtime ./runtime

# Pre-cache the vendored lib's transitive npm deps (zod-to-json-schema) and
# zod itself, which the lib only imports as types: zod-cache.ts imports it the
# way a function's args do (scripts/image-offline-test.sh checks it offline).
# Without this, the first deploy on a fresh image triggers a registry fetch
# from inside the worker, which can be slow on cold starts and (more
# importantly) fails when ALLOWED_HOSTS locks the worker out of the public
# internet.
#
# The cache runs as root (we're pre-USER) so /deno-dir/* ends up owned
# by root by default. Chown after so the `deno` user can still write
# new cache entries at runtime when a function imports an npm: spec we
# didn't pre-cache (e.g. a freshly-published @excalibase/server version).
COPY --chown=deno:deno zod-cache.ts .
RUN deno cache server.ts /app/vendor/excalibase-server/index.mjs zod-cache.ts && \
    chown -R deno:deno /deno-dir && \
    mkdir -p /deno-dir/location_data && \
    chown root:root /deno-dir/location_data && \
    chmod 555 /deno-dir/location_data

USER deno

# Tell the runtime where the vendored lib lives so the worker permissions
# grant scoped `read` access to that directory only.
ENV EXCALIBASE_VENDORED_LIB_DIR=/app/vendor/excalibase-server

# EXC-336: the Cache API keeps its data on disk, shared by every request,
# function and project on the runtime: under TMPDIR on older Deno, under
# /deno-dir/location_data on newer (2.9). Deleting the global is no boundary (a
# nested worker starts with fresh globals), so nothing here can write to either
# and the cache cannot open at all. (location_data is made root-owned after the
# chown of /deno-dir to the deno user, or that chown would give it back.)
ENV TMPDIR=/nonexistent

EXPOSE 8000

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
  CMD deno eval "const r = await fetch('http://localhost:8000/health'); if (!r.ok) Deno.exit(1);" || exit 1

# `--allow-read=/app/vendor` so the parent process can load the import-map
# target. Without this the worker's scoped `read` would fail at
# module-resolve time even though the worker permissions allow it (Deno
# enforces the parent's permissions as the upper bound).
CMD ["deno", "run", "--allow-net", "--allow-read=/app/vendor,/app/runtime/process_shim.mjs,/run/secrets/runtime-secret", "--allow-env=RUNTIME_SECRET,RUNTIME_SECRET_FILE,RUNTIME_SECRET_FROM_ENV,ALLOWED_HOSTS,PORT,EXCALIBASE_FUNCTIONS_V2,EXCALIBASE_PROVISIONING_URL,EXCALIBASE_RUN_MAX_DEPTH,EXCALIBASE_VENDORED_LIB_DIR,EXCALIBASE_SHUTDOWN_DRAIN_MS,EXCALIBASE_MAX_REQUEST_WORKERS,EXCALIBASE_MAX_QUEUED_REQUESTS,EXCALIBASE_INVOKE_TIMEOUT_MS,EXCALIBASE_WARM_IDLE_TTL_MS,EXCALIBASE_MEMORY_LIMIT_BYTES,EXCALIBASE_WORKER_MAX_CALLS,EXCALIBASE_WORKER_MEMORY_MARK_BYTES,EXCALIBASE_WORKER_MAX_IN_FLIGHT", "--unstable-worker-options", "server.ts"]
