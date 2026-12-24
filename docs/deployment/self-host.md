# Self-hosting without cloud accounts

A self-hosted install needs no AWS or Resend account, and sends its own
sign-up mail through any SMTP relay you name. Static Sites are the one piece
that still needs Cloudflare (see "Known limit: Sites need Cloudflare"). This
page lists the exact settings for each piece a cloud install gets from a
provider.
Values are given for the Kubernetes chart (`charts/platform-aio` in
`excalibase-service`), the `rke2/install-platform.sh` environment, and the
provisioning server's own environment (single host).

## Single host: never prune the server

On a single host, `docker system prune`, `docker container prune` and `docker volume prune` can delete a
paused project's database. See [Never prune this server](docker-local.md#never-prune-this-server) for why
and what to run instead.

## Email through your own SMTP relay

Sign-up verification, password reset and invitation emails go through any
SMTP relay (Postfix, a mail provider's SMTP endpoint, Mailpit for testing).
Without an email provider only the first admin can sign up; every later
sign-up answers 503.

| Server env | Chart value | `install-platform.sh` env | Default | Notes |
|---|---|---|---|---|
| `EMAIL_PROVIDER=smtp` | `email.provider: smtp` | `EMAIL_PROVIDER=smtp` | `ses` | |
| `SMTP_HOST` | `email.smtp.host` | `SMTP_HOST` | — | Required. |
| `SMTP_PORT` | `email.smtp.port` | `SMTP_PORT` | by TLS mode | 587 for `starttls`, 465 for `tls`, 25 for `none`. |
| `SMTP_TLS` | `email.smtp.tls` | `SMTP_TLS` | `starttls` | `starttls`, `tls` (implicit, port 465) or `none`. |
| `SMTP_USERNAME` / `SMTP_PASSWORD` | `email.smtp.credentialsSecret` | `SMTP_CREDENTIALS_SECRET` | — | Secret keys `username` and `password`. Leave unset for a relay that needs no login. |
| `SMTP_CA_FILE` | `email.smtp.caSecret` | `SMTP_CA_SECRET` | — | Secret key `ca.crt`: trusts a relay whose certificate a private CA issued. System roots are always trusted. |
| `EMAIL_FROM_ADDRESS` / `EMAIL_FROM_NAME` | `email.fromAddress` / `email.fromName` | `EMAIL_FROM_ADDRESS` | `noreply@excalibase.io` | Use an address your relay may send as. |

No relay is bundled. A relay we shipped would send from your server's own IP,
and mail from there is rejected or filed as spam: most hosts block outbound
port 25, and receivers want reverse DNS, SPF and DKIM for your domain, which
only you can publish. There is also no official, maintained MTA image to pin,
and a relay we run is a relay that can be abused. Use your domain's mail
provider, or a Postfix you run, as the SMTP relay. For whatever sends the mail:
publish an SPF record that names it, sign with DKIM, and set
`EMAIL_FROM_ADDRESS` to an address on that domain.

To try the flow without real delivery, run Mailpit
(`docker run -p 1025:1025 -p 8025:8025 axllent/mailpit`), set `SMTP_HOST` to it,
`SMTP_PORT=1025`, `SMTP_TLS=none`, and read the mail at http://localhost:8025.
Do not use that setup for real users.

Security:

- The settings are checked at boot: `SMTP_HOST` must be a bare host name or IP
  (no `host:port`, no `smtp://`), a username needs a password and a password
  needs a username.
- `starttls` refuses a relay that does not offer STARTTLS, and both TLS modes
  verify the relay's certificate. There is no "skip verify" switch; give a
  private CA with `caSecret` instead.
- `none` sends in plain text. It is meant for a relay on the same private
  network and refuses credentials: a login is never sent without TLS.
- The password is read only from the Secret and never logged. The boot log
  names the host, TLS mode, whether a login is used and the from-address.
- A bad SMTP setting stops provisioning at boot instead of failing the first
  sign-up.

### Kubernetes (chart)

```bash
kubectl -n excalibase-platform create secret generic smtp-creds \
  --from-literal=username=excalibase@example.com --from-literal=password='...'
# Only for a relay with a private CA:
kubectl -n excalibase-platform create secret generic smtp-ca --from-file=ca.crt=./relay-ca.pem

helm upgrade --install platform-aio charts/platform-aio -n excalibase-platform \
  --set email.provider=smtp \
  --set email.smtp.host=smtp.example.com \
  --set email.smtp.credentialsSecret=smtp-creds \
  --set email.fromAddress=noreply@example.com \
  ...
```

With `rke2/install-platform.sh`, export the same settings instead:

```bash
EMAIL_PROVIDER=smtp SMTP_HOST=smtp.example.com SMTP_CREDENTIALS_SECRET=smtp-creds \
EMAIL_FROM_ADDRESS=noreply@example.com rke2/install-platform.sh
```

### Single host (provisioning env)

```bash
EMAIL_PROVIDER=smtp
SMTP_HOST=smtp.example.com
SMTP_PORT=587
SMTP_TLS=starttls
SMTP_USERNAME=excalibase@example.com
SMTP_PASSWORD=...            # from your secret store, not a committed file
EMAIL_FROM_ADDRESS=noreply@example.com
```

The single-host compose file passes `SMTP_HOST`, `SMTP_PORT`, `SMTP_TLS`,
`SMTP_USERNAME` and `SMTP_PASSWORD` from `.env`. It does not mount a CA file,
so a relay there needs a certificate a public CA issued.

### Check it

Sign up a second user in Studio: the verification email arrives and its link
opens Studio. The provisioning log shows
`SMTP sender configured (host=... tls=starttls auth=true ...)` at start; a
relay that refuses STARTTLS, an untrusted certificate or a wrong password
appears there as the sign-up's error.

## Known limit: Sites need Cloudflare

Static Sites are served from Cloudflare's edge (ADR 0043), so a self-hosted
install without a Cloudflare account has no Sites: no upload deploys, no git
builds. Nothing else depends on it. The workaround is to run the frontend as a
container (app hosting), which serves it from your own host. A built-in way to
serve Sites without Cloudflare is not planned yet.

## Vault unseal without a cloud KMS (manual unseal)

The platform vault holds every project's database credentials and the JWT
signing key. It is encrypted at rest and must be unsealed with its key before
anything can use it. There are three ways to hold that key:

| Provider | Key kept | After a restart | Use |
|---|---|---|---|
| `awskms` (default) | Only a ciphertext under your AWS KMS key | Unseals itself | Production with AWS |
| `manual` | **Nowhere on the server**; the admin keeps it | **Sealed until an admin unseals it** | Self-hosting without a cloud KMS |
| `plaintext` | In the `platform-bootstrap` Secret | Unseals itself | Development only (`devPlaintext: true`) |

The trade-off: `manual` means a stolen disk, backup or Secret dump cannot open
the vault, but every restart of provisioning (upgrade, node reboot, eviction)
leaves projects unservable until someone unseals it. While sealed, Studio
redirects to the unseal screen, auth stays unready and logs
`the vault is sealed: waiting for a platform admin to unseal it`, and project
APIs that need credentials fail. A Deployment left waiting longer than its
progress deadline shows `ProgressDeadlineExceeded`; its pods still become
ready on their own once the vault is unsealed. Lose every copy of the key and the vault (and
the project credentials in it) cannot be recovered.

| Server env | Chart value | `install-platform.sh` / `install-all.sh` env |
|---|---|---|
| `VAULT_UNSEAL_PROVIDER=manual` | `vault.unseal.provider: manual` | `VAULT_UNSEAL_MANUAL=true` |

`manual` refuses `VAULT_UNSEAL_KEY`, `VAULT_UNSEAL_KEY_CIPHERTEXT`,
`VAULT_KMS_KEY_ID` and a remote `VAULT_URL`, so no key can be handed to the
server by configuration. On the docker provisioner it also turns off the
`STORAGE_PATH/unseal.key` file.

### First start

1. Install (Kubernetes):

   ```bash
   helm upgrade --install platform-aio charts/platform-aio -n excalibase-platform \
     --set vault.unseal.provider=manual ...
   # or: VAULT_UNSEAL_MANUAL=true rke2/install-platform.sh
   ```

   The bootstrap Job neither initializes nor unseals the vault; auth and
   graphql become ready only after step 3.
2. Read the one-time setup token and open Studio at `https://<studio>/setup`:

   ```bash
   kubectl -n excalibase-platform get secret platform-setup-token -o jsonpath='{.data.token}' | base64 -d; echo
   ```

   Create the platform admin with it.
3. Studio asks to initialize the vault: choose the number of key shares and
   how many are needed to unseal (Shamir; 1 of 1 is fine for one admin). The
   keys are shown **once**: store them off the server (password manager,
   printed copy in a safe). Then submit them to unseal.

### After every restart

Unseal in Studio (any page redirects to `/setup`; sign in as a platform admin
and paste the key), or with the CLI inside the provisioning pod — the key and
token are prompted for without echo and never go on the command line:

```bash
kubectl -n excalibase-platform exec -it deploy/provisioning -- excalibase-provisioning vault status
kubectl -n excalibase-platform exec -it deploy/provisioning -- excalibase-provisioning vault unseal
# Platform admin token: (a PAT, or set EXCALIBASE_TOKEN inside the pod)
# Unseal key (1 of 1):
```

Single host (`deploy/single-host`): `./init.sh ... --manual-unseal`, then
`docker exec -it excalibase-provisioning excalibase-provisioning vault unseal`;
see [docker-local.md](./docker-local.md#manual-vault-unseal).

Before you need it, make [a token that only unlocks](./docker-local.md#a-token-that-only-unlocks)
and keep it apart from the key: it unseals with the command above when no admin
can sign in because authenticator codes cannot be checked on a sealed vault.

Unseal, init, seal and rekey are allowed to platform admins only, limited to
10 calls per minute per address, and written to the platform audit log
(`audit_log`, actions `vault.*`) with the outcome and progress, never the key.

## Object storage without a cloud bucket (bundled RustFS)

Tenant backups (WAL archiving, base backups, point-in-time restore), customer
files (Studio Storage, `/storage/v1`) and the platform database's own backups
need an S3-compatible store. A self-hosted install can run one inside the
platform: [RustFS](https://github.com/rustfs/rustfs) (Apache-2.0), pinned by
digest in the chart. R2 or any S3 store stays selectable.

How it is used:

- **Three buckets, three keys.** `excalibase-backups` (tenant backups),
  `excalibase-storage` (customer files), `excalibase-platform-db` (platform
  database). Each key is limited to its own bucket by a policy; the root key
  is used only by the setup Job. All keys are generated at install and kept
  in Secrets (`objectstore-root`, `-backups`, `-files`, `-platform-db`) across
  upgrades and uninstall.
- **Tenants never hold a store key.** Projects get STS sessions narrowed to
  their own prefix (`BACKUP_CREDENTIALS_PROVIDER=sts`), renewed by
  provisioning, exactly as on MinIO. Verified against RustFS 1.0.7: a session
  writes and lists inside its prefix and is denied outside it, and it cannot
  delete or overwrite another project's object. RustFS 1.0.1 and older have
  published authorization flaws (fixed in 1.0.2); upgrade by pulling the new
  image on the same volume, and copy the volume first if you want a way back.
- **Network.** RustFS is reachable only from provisioning, the setup Job, the
  platform database and tenant database pods (their Barman sidecars). Customer
  app pods cannot reach it. Only the customer-file bucket is exposed through
  the edge, at `publicUrl`, and every object there needs a signed link.
- **Data.** One RustFS pod on a ReadWriteOnce volume (`rustfs-data`, kept on
  uninstall). This is a single copy on one disk: back up the volume or the
  node, or point backups at an off-site store for disaster recovery.
- **Not for high availability.** It is for single-server and trial installs. An
  install that should survive losing a server needs a store outside the
  cluster: see [high-availability.md](./high-availability.md).

| Chart value | `install-platform.sh` env | Default | Notes |
|---|---|---|---|
| `objectStore.bundled.enabled` | `OBJECT_STORE=bundled` | chart: `false`; script: `bundled` when the namespace has no `r2-creds` Secret, else `external` | |
| `provisioning.backupCredentials.provider: sts` | set by the script | `r2` | Required with the bundled store. |
| `objectStore.bundled.publicUrl` | `OBJECT_STORE_PUBLIC_URL` | — | Origin browsers open file links at, e.g. `https://files.example.com`; point its DNS at the edge. Without it, file links are signed for the in-cluster address only. |
| `objectStore.bundled.storage` | `OBJECT_STORE_SIZE` | `50Gi` | |
| `objectStore.bundled.storageClass` | the tenant storage class | cluster default | |
| `objectStore.bundled.corsOrigins` | — | `*` | Origins allowed to use signed links from a browser. |
| `platformDb.backup.enabled` (+ `schedule`, `retention`) | on with the bundled store | `false` | Endpoint, bucket and Secret default to the bundled store; `PLATFORM_DB_BACKUP_ENDPOINT` still sends them elsewhere. |

### Kubernetes (chart)

```bash
helm upgrade --install platform-aio charts/platform-aio -n excalibase-platform \
  --set objectStore.bundled.enabled=true \
  --set provisioning.backupCredentials.provider=sts \
  --set objectStore.bundled.publicUrl=https://files.example.com \
  --set platformDb.backup.enabled=true \
  --set-string 'platformDb.backup.schedule=0 0 2 * * *' --set platformDb.backup.retention=10d \
  ...
# install-platform.sh: nothing to set on a fresh install; optionally
# OBJECT_STORE_PUBLIC_URL=https://files.example.com OBJECT_STORE_SIZE=200Gi
```

The Barman Cloud plugin must be installed for the platform database's
backups (`charts/background/barman-cloud-plugin/install.sh`).

### Single host

`deploy/single-host` bundles the same store by default, with no setting:
backups and customer files, served at `https://files.<domain>`. See
[docker-local.md](./docker-local.md#object-storage).

### Using R2 or S3 instead

Keep `objectStore.bundled.enabled=false` (or `OBJECT_STORE=external`) and
create the operator Secrets as before: `r2-creds` / `provisioning.backupStore`
for tenant backups with `backupCredentials.provider` `r2` (Cloudflare R2) or
`sts` (an S3 store with STS, e.g. MinIO or RustFS elsewhere), `storage-creds`
for customer files, and `platformDb.backup.s3.*` for the platform database.

### Check it

`kubectl -n excalibase-platform logs job/objectstore-setup` ends with
`OBJECT STORE READY`. Take a backup of a project in Studio (Operations →
Backups → Trigger Backup), restore it to a point in time, and upload and
download a file in Storage. `kubectl -n excalibase-platform get cluster
platform-db -o jsonpath='{.status.conditions[?(@.type=="ContinuousArchiving")].status}'`
is `True` once the platform database archives to the bundled store.

## Upgrading a single host

If a project's database was restored in place before this version, take one
backup of it after the upgrade (Operations → Backups → Trigger Backup). Until
then a restore to a later point in time can pick a backup from before that
restore and fail.

Such a project also has no record of that restore, so a restore by transaction
id (`targetXid`), LSN (`targetLsn`) or restore point name (`targetName`) is not
refused for it, and can land on a moment from the wrong history. Restore that
project to a time (`targetTime`) or from a backup instead.

After an upgrade, an app built on Alpine may need its project paused and resumed
once: see [Upgrading: Alpine apps and their database](./docker-local.md#upgrading-alpine-apps-and-their-database).
