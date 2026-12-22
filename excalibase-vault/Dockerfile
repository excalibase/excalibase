# EXC-881: CI builds from the mirror of Docker Hub (--build-arg HUB_MIRROR=ghcr.io/excalibase/mirror/); empty pulls Docker Hub.
ARG HUB_MIRROR=
FROM ${HUB_MIRROR}golang:1.26.12-alpine@sha256:4d2cf55d41880773be5cf6ad35fbdd53d3555d44e476a7892594482eac973bbe AS builder

WORKDIR /build

# Copy the entire monorepo for the replace directive
COPY server-go/ server-go/
COPY excalibase-vault/ excalibase-vault/

WORKDIR /build/excalibase-vault

RUN go mod download
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /vault ./cmd/server/

FROM ${HUB_MIRROR}alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf

RUN apk --no-cache add ca-certificates
COPY --from=builder /vault /vault

EXPOSE 24010

ENTRYPOINT ["/vault"]
