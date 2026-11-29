# The EXC-899 egress limiter: one static-enough `tc` and what it loads, on an empty root. It runs
# `tc qdisc replace dev eth0 root tbf ...` inside an app's network namespace holding NET_ADMIN, so it
# has no shell, no package manager and nothing else a stolen NET_ADMIN could be turned into.
ARG HUB_MIRROR=
FROM ${HUB_MIRROR}alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf AS tc
RUN apk add --no-cache iproute2-tc=7.0.0-r0
# tc, the libraries ldd names for it and the musl loader, each at its own path.
RUN set -eu; \
    mkdir -p /out; \
    binary="$(command -v tc)"; \
    for file in "$binary" $(ldd "$binary" | awk '$3 ~ /^\// {print $3}') /lib/ld-musl-*.so.1; do \
      mkdir -p "/out$(dirname "$file")"; \
      cp -L "$file" "/out$file"; \
    done

FROM scratch
COPY --from=tc /out/ /
ENV PATH=/sbin
ENTRYPOINT ["/sbin/tc"]
