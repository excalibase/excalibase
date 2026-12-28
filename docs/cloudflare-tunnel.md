# Reach a database through your own Cloudflare Tunnel (EXC-926)

The `cloudflare-tunnel` template runs Cloudflare's `cloudflared` connector as an app in your project, with the token of a tunnel in **your own** Cloudflare account. The connector dials out to Cloudflare; nothing connects to it. Your database then needs no public port at all: you reach it through Cloudflare, behind your own Cloudflare Access policy, from any network that allows outbound HTTPS.

Cloudflare Tunnel and Access are Cloudflare's products under your account: their users, seats (Zero Trust Free allows up to 50 users) and limits are yours. Excalibase never sees your Cloudflare credentials, only the tunnel token you paste in.

## Availability

- Behind the flag `tunneltemplate` (off by default) and the catalog flag `templatecatalog`. Off, the template answers as an unknown template (404) and Studio does not list it.
- Every plan, Free included. The connector is one app: it counts toward the plan's apps and runs at the plan's app size (there is no smaller per-app size yet).
- Its traffic counts toward the plan's outbound bandwidth: on Free, the per-app cap and the monthly allowance in [egress-cap.md](egress-cap.md) apply to everything your database sends through the tunnel.
- It needs a vault: the token is stored as the app's secret.

## What the connector may reach

On Kubernetes the app gets its own Cilium policy instead of the usual internet egress:

| Allowed | Where |
|---------|-------|
| DNS | kube-dns, port 53 |
| Your database | this project's Postgres and DocumentDB pods (5432, and 10260 for DocumentDB's MongoDB protocol), MySQL pods (3306) |
| Cloudflare's tunnel edge | `198.41.192.0/24`, `198.41.200.0/24`, `2606:4700:a0::/48`, `2606:4700:a8::/48`, port 7844 TCP and UDP (region1 and region2.v2.argotunnel.com) |

Everything else is closed: the internet at large, private ranges, and every other app of the project in both directions, even with the project's private network on. So a tunnel can only ever front your database, never another app. `cloudflared` runs with `--no-autoupdate`, so it needs no port 443; Cloudflare's optional update and post-quantum reporting hosts are not reached, which only logs a warning. `--region us` and FedRAMP endpoints are not opened.

The image is `cloudflare/cloudflared` 2026.11.2, pinned by digest. Excalibase bumps the digest; the connector never updates itself. Its only port is the metrics listener on 2000, used as the health probe and reachable by nothing in the project.

On a single host (Docker or Podman) the same template deploys the same app: no route, no published port, no edge. Two differences, stated plainly, and one thing that is the same:

- The connector can reach Cloudflare only if the host gives apps egress (`APP_EGRESS`); with `APP_EGRESS=none` it starts and cannot connect.
- Egress there is the host's, for every app alike: the connector is **not** fenced to Cloudflare's ranges and the database as it is on Kubernetes.
- Readiness is the same on both: the single-host runtime builds its check from the same probe, so the app is ready only when cloudflared's `/ready` answers and a wrong token never shows as running.

## Set it up

1. **Create the tunnel.** In the Cloudflare dashboard: Zero Trust, Networks, Tunnels, *Create a tunnel*, type *Cloudflared*. Name it and copy the token from the install command (the long string after `--token`). Skip the install step: Excalibase runs the connector.
2. **Deploy the connector.** In Studio: your project, Containers, Templates, *Cloudflare Tunnel connector*, Deploy. Paste the token into *Tunnel token*. It is stored as the app's secret and never shown again. The tunnel shows as *Healthy* in Cloudflare once the app runs.
3. **Point a hostname at the database.** In the tunnel's *Public hostname* tab, add a hostname such as `db.example.com`, service type **TCP**, URL `<internal host>:<port>`:

   | Database | Internal host | Port |
   |----------|---------------|------|
   | Postgres | the host your apps get as `PGHOST` (the host in `${{ db.DATABASE_URL }}`) | 5432 |
   | MySQL | the host your apps get as `MYSQL_HOST` | 3306 |
   | DocumentDB, MongoDB protocol | the gateway Service `<project-id>-documentdb` | 10260 |
   | DocumentDB, Postgres protocol | as Postgres | 5432 |

4. **Protect it.** Zero Trust, Access, Applications, *Add an application*, *Self-hosted*, the same hostname, with a policy that allows only you (for example your e-mail addresses). Without an Access application the hostname is open to anyone who finds it.
5. **Connect.** On your machine, install `cloudflared` and open a local port to the hostname. The first connection opens a browser to log in through Access.

   ```sh
   cloudflared access tcp --hostname db.example.com --url localhost:15432
   ```

   Then connect to `localhost` as you would to the database, with the credentials Studio gave you:

   ```sh
   # Postgres (and DocumentDB's Postgres side)
   psql "postgresql://<user>:<password>@localhost:15432/<database>?sslmode=require"

   # MySQL: open the tunnel with --url localhost:13306
   mysql -h 127.0.0.1 -P 13306 -u <user> -p --ssl-mode=REQUIRED <database>

   # DocumentDB, MongoDB protocol: open the tunnel with --url localhost:20260
   mongosh "mongodb://<user>:<password>@localhost:20260/?tls=true&tlsAllowInvalidHostnames=true&authMechanism=SCRAM-SHA-256&retryWrites=false&tlsCAFile=<project>-ca.crt"
   ```

   `tlsCAFile` names the certificate authority: save the field `caCertificate` of `GET /api/projects/{id}/db-endpoint` (or of the MCP tool `get_db_endpoint`) under that name in the folder you connect from. With a public port open, the Connect tab offers it as a download.

   `retryWrites=false` turns off automatic write retries: after a lost connection a repeated update could be applied twice. Your app gets an error instead and can check before trying again.

   The database's certificate names its own host, not `localhost`, so a client that checks the name (`sslmode=verify-full`, MySQL `VERIFY_IDENTITY`) refuses it; use the modes above, which still encrypt, or map the certificate's name to `127.0.0.1` in your hosts file.

## Caveats

- **Service tokens are unverified.** Cloudflare documents Access service tokens as HTTP headers. Whether `cloudflared access tcp` accepts a service token on the Free plan, so a server could connect without a browser login, has not been verified; until it is, plan on the browser login.
- **Not yet tried end to end on Excalibase.** The template, its fence and its single-host parity are tested; a connection through a real Cloudflare account is pending a first try.
- A leaked token is your tunnel: revoke it by deleting or rotating the tunnel in Cloudflare, then deploy the template again with the new token (or delete the app).
- Pausing or deleting the app closes the tunnel; your database's own public port, if you turned one on, is unaffected and separate.
