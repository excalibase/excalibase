# Matrix 4: Docker remote + TLS

The platform runs somewhere (binary, container, another host) and provisions
Postgres containers on a **remote Docker host** over TCP with mutual TLS.

Use this when:

- You want Docker mode but don't want to mount the local socket.
- Your Docker host is on a dedicated VM you manage separately.
- You need multiple platform instances provisioning to the same Docker host.

> **Trade-off vs K8s mode:** mTLS protects the wire, but possessing a valid
> client cert still grants root-equivalent control of the remote daemon —
> there is no platform-enforced per-project isolation. If you need
> ServiceAccount + Role + namespace isolation, use matrix 1 or 2 (K8s)
> instead. Even single-node distros (k0s, k3s, RKE2, MicroK8s — including
> rootless) provide that surface.

## Target Docker host setup

On the Docker host, enable the remote TLS socket per the Docker docs
(<https://docs.docker.com/engine/security/protect-access/>). Summary:

1. Generate CA, server, and client certs.
2. Start `dockerd` with:

   ```bash
   dockerd \
     --tlsverify \
     --tlscacert=/etc/docker/certs/ca.pem \
     --tlscert=/etc/docker/certs/server-cert.pem \
     --tlskey=/etc/docker/certs/server-key.pem \
     -H=0.0.0.0:2376 \
     -H=unix:///var/run/docker.sock
   ```

3. Open TCP 2376 only to the platform host (firewall or security group).

## Platform environment

Copy the **client** cert bundle (`ca.pem`, `cert.pem`, `key.pem`) to a
directory on the platform host. Then:

```bash
export DEPLOYMENT_MODE=selfhosted
export CORS_ORIGINS="https://studio.example.com"
export PUBLIC_BASE_URL="https://api.example.com"
export STUDIO_URL="https://studio.example.com"
export STORAGE_PATH=/var/lib/excalibase
# No proxy in front: clients reach PORT directly. The public listener is
# required but unused here; it must use a port other than PORT.
export PUBLIC_PORT=24006
export TRUSTED_PROXY_CIDRS=127.0.0.1
# Platform store — Postgres required in both modes (no SQLite). Point at a
# Postgres reachable from this host (local container or managed PG).
export PLATFORM_DB_URL="postgres://platform:CHANGEME@platform-db:5432/platform?sslmode=disable"
export DENO_RUNTIME_SECRET=$(openssl rand -hex 32)

export PROVISIONER_MODE=docker
export DOCKER_HOST="tcp://dockerhost.example.com:2376"
export DOCKER_TLS_VERIFY=1
export DOCKER_CERT_PATH=/etc/excalibase/docker-certs

./excalibase-provisioning
```

`excalibase-provisioning` is the binary built from `server-go/cmd/server`.

The contents of `DOCKER_CERT_PATH` must be:

```
/etc/excalibase/docker-certs/
├── ca.pem
├── cert.pem
└── key.pem
```

## How the platform finds the host

From the Docker client priority order (matches the K8s client pattern):

1. **`DOCKER_HOST=tcp://...` + `DOCKER_TLS_VERIFY=1` + `DOCKER_CERT_PATH=...`**
   ← this matrix
2. `DOCKER_HOST=unix:///...` — explicit socket path
3. Fallback: `/var/run/docker.sock` (matrix 3)

Internally the client uses `github.com/docker/docker/client.NewClientWithOpts`
with `FromEnv`, which reads these standard variables — the same ones the
`docker` CLI uses. You can sanity-check your setup by running:

```bash
DOCKER_HOST=tcp://... DOCKER_TLS_VERIFY=1 DOCKER_CERT_PATH=... docker ps
```

If that works, the provisioning binary will connect the same way.

## docker-compose.yml (platform as container)

If the platform itself runs as a container on a third host:

```yaml
version: "3.9"

services:
  provisioning:
    image: docker.io/excalibase/provisioning:${TAG}   # a released version, as in deploy/single-host/compose.yaml
    restart: unless-stopped
    ports:
      - "24005:24005"
    environment:
      DEPLOYMENT_MODE: selfhosted
      CORS_ORIGINS: "https://studio.example.com"
      PUBLIC_BASE_URL: "https://api.example.com"
      STUDIO_URL: "https://studio.example.com"
      # No proxy in front: clients reach PORT directly and are keyed by their
      # own address. The public listener is required but unused here.
      PUBLIC_PORT: "24006"
      TRUSTED_PROXY_CIDRS: "127.0.0.1"
      STORAGE_PATH: /var/lib/excalibase
      # Postgres required in both modes (no SQLite fallback).
      PLATFORM_DB_URL: "postgres://platform:${PLATFORM_DB_PASSWORD}@platform-db:5432/platform?sslmode=disable"
      DENO_RUNTIME_SECRET: ${DENO_RUNTIME_SECRET}
      PROVISIONER_MODE: docker
      DOCKER_HOST: "tcp://dockerhost.example.com:2376"
      DOCKER_TLS_VERIFY: "1"
      DOCKER_CERT_PATH: /certs
    volumes:
      - ./docker-certs:/certs:ro
      - excalibase-data:/var/lib/excalibase

volumes:
  excalibase-data:
```

## Verification

```bash
./excalibase-provisioning &
curl http://localhost:24005/healthz      # answers: ok
curl http://localhost:24005/readyz
```

Sign in to Studio (`STUDIO_URL`) and create a project. `POST /api/provision`
needs a signed-in caller, so it is not a one-line `curl`. Then look on the
remote host for the container the platform made; every container it creates
carries the label `excalibase.managed`:

```bash
ssh dockerhost docker ps --filter label=excalibase.managed
```

## Troubleshooting

- **`x509: certificate signed by unknown authority`** — `DOCKER_CERT_PATH`
  missing `ca.pem` or mismatched CA. The CA that signed the *server* cert
  must match `ca.pem` in the client directory.
- **`tls: bad certificate`** — server cert's SAN list doesn't include the
  hostname you set in `DOCKER_HOST`. Regenerate with the right DNS name.
- **Connection refused on 2376** — `dockerd` not listening on TCP, or the
  firewall dropped the packet.
- **Slow cold starts** — TLS handshake is ~30-80ms. Normal. Pool connections
  if it's a problem (the Docker SDK does by default).
