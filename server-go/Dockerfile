# EXC-881: CI builds from the mirror of Docker Hub (--build-arg HUB_MIRROR=ghcr.io/excalibase/mirror/); empty pulls Docker Hub.
ARG HUB_MIRROR=
FROM ${HUB_MIRROR}golang:1.26.12-alpine@sha256:4d2cf55d41880773be5cf6ad35fbdd53d3555d44e476a7892594482eac973bbe AS build

RUN apk add --no-cache gcc musl-dev

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=1 go build -o /bin/excalibase-provisioning ./cmd/server/
# The help assistant's copy of the published docs (EXC-1190). The build fails when they cannot be read in full.
RUN CGO_ENABLED=0 go run ./cmd/helpdocs -out /help-docs.json
# The single-host engine proxy ships in this image so it needs no pipeline of its own.
RUN CGO_ENABLED=0 go build -o /bin/excalibase-engine-proxy ./cmd/engine-proxy/
# Copied into every app container on a single host as its readiness check: static, so any image runs it.
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /bin/excalibase-app-probe ./cmd/app-probe/
# The log forwarder pod (EXC-658) runs this image with this binary as its command.
RUN CGO_ENABLED=0 go build -o /bin/excalibase-log-forwarder ./cmd/log-forwarder/
# A single host's git builds reach the internet only through this proxy (EXC-671), one per build.
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /bin/excalibase-build-egress ./cmd/build-egress/
# The S3 endpoint (EXC-630) runs this image as its own Deployment with this binary as its command.
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /bin/excalibase-s3gateway ./cmd/s3gateway/
# The SSH bastion (EXC-966) runs this image as its own Deployment with this binary as its command.
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /bin/excalibase-sshbastion ./cmd/sshbastion/
# The serverless waker DaemonSet (EXC-995) runs this image with this binary as its command.
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /bin/excalibase-waker ./cmd/waker/

FROM ${HUB_MIRROR}alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf

# iptables for the single host's firewall (EXC-683), which runs this image: in
# the image, so a start with no network still sets its rules. Both backends: it
# uses the one holding Docker's DOCKER-USER chain.
# iproute2-tc: this image is also the egress limiter, which sets an app's bandwidth cap with tc (EXC-899).
RUN apk add --no-cache ca-certificates ip6tables iproute2-tc iptables iptables-legacy sqlite-libs
COPY --from=build /bin/excalibase-provisioning /bin/excalibase-provisioning
COPY --from=build /bin/excalibase-engine-proxy /bin/excalibase-engine-proxy
COPY --from=build /bin/excalibase-app-probe /usr/local/bin/excalibase-app-probe
COPY --from=build /bin/excalibase-log-forwarder /bin/excalibase-log-forwarder
COPY --from=build /bin/excalibase-build-egress /bin/excalibase-build-egress
COPY --from=build /bin/excalibase-s3gateway /bin/excalibase-s3gateway
COPY --from=build /bin/excalibase-sshbastion /bin/excalibase-sshbastion
COPY --from=build /bin/excalibase-waker /bin/excalibase-waker
COPY --from=build /help-docs.json /usr/share/excalibase/help-docs.json

# Bundle watcher Helm chart so provisioning can auto-deploy per-tenant CDC watchers.
# Path matches default WATCHER_CHART_PATH env.
COPY charts/excalibase-watcher-go /charts/excalibase-watcher-go

RUN adduser -D -u 1000 appuser
# Writable state dir for the docker provisioner's persisted vault unseal key
# (STORAGE_PATH/unseal.key). A fresh named volume mounted here inherits this
# ownership, so the non-root user can write it. Vault data itself lives in the
# platform Postgres; cloud mode never touches this dir.
RUN mkdir -p /var/lib/excalibase && chown appuser:appuser /var/lib/excalibase
# The single host's app routes (EXC-575): written here, read by the edge from the same volume.
RUN mkdir -p /srv/excalibase-app-routes && chown appuser:appuser /srv/excalibase-app-routes
# The engine proxy writes the platform's bridges here for the host firewall (EXC-683): as
# uid 1000 on Docker (init.sh), as the user namespace's root on rootless Podman.
RUN mkdir -p /var/lib/excalibase-bridges && chown appuser:appuser /var/lib/excalibase-bridges && chmod 0755 /var/lib/excalibase-bridges
# A single host's registry key and its public half (EXC-677): a fresh named volume mounted on either inherits
# this owner, so the one-shot that makes the key needs neither root nor a capability.
RUN mkdir -p /var/lib/excalibase-app-registry/key /var/lib/excalibase-app-registry/public \
    && chown -R appuser:appuser /var/lib/excalibase-app-registry && chmod 0700 /var/lib/excalibase-app-registry/key
# Where a publish takes in a built image on a single host: a volume of its own takes this owner.
RUN mkdir -p /var/lib/excalibase-app-build-spool \
    && chown appuser:appuser /var/lib/excalibase-app-build-spool \
    && chmod 0700 /var/lib/excalibase-app-build-spool
USER appuser
ENV WATCHER_CHART_PATH=/charts/excalibase-watcher-go
ENV STORAGE_PATH=/var/lib/excalibase

EXPOSE 24005

ENTRYPOINT ["/bin/excalibase-provisioning"]
