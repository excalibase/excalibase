# Previews of container apps (EXC-660)

A preview runs a pull request's code as a small container of its own, at its own link, so a change can be tried before
it is merged. It is off by default: the server answers 404 on every route below until `FEATURE_APPPREVIEWS=true`. The flag needs `FEATURE_APPGITBUILDS` too, because a preview is built from the app's
connected repository.

Previews are for Kubernetes installs. On a single host the preview routes answer that git builds are not offered there. The network rules below need Cilium. The operator view of the same feature is in
[`OPERATOR.md`](../OPERATOR.md) section 6.5f.

## What a preview is

- One per open pull request of the repository an app is connected to. A push to the pull request builds again and keeps
  the same preview and the same link; closing or merging the pull request removes the preview.
- It starts the way its app starts (same port and health check) on the smallest tier, one replica. It gets no disk, no
  pre-deploy command and no database reference from the app.
- The app's own deploy is never touched. A preview is a hidden app of the project: it is not in the app list and does not
  count toward the plan's app limit, but it does count toward the preview limit (below).
- Its address is `https://pv-<26 random characters>-<the project id without its proj- prefix>.<apps domain>`. The random part is 128 bits, so the link
  cannot be guessed; anyone who has the link can open the preview, so treat it like a secret link. Previews are not
  behind a sign-in.
- The pull request's commit shows a status check named `excalibase/preview: <app name>` with the outcome. The link is
  put on the check for private repositories; for public ones only when the Admin opts in to public links.

## Turn previews on

Per app, in Studio (container page, Previews) or through the API or MCP:

| Mode | Meaning |
|---|---|
| `off` | No pull request gets a preview. The default for a connected app. |
| `pull-requests` | Each open pull request from the same repository gets one. |

Developer and above set the mode (`PUT /api/projects/{id}/apps/{app}/previews/mode` with `{"mode":"pull-requests"}`).
Turning previews off stops new ones; the previews that exist go when their pull request closes, when the sweep reaches
them, or when you remove them by hand.

## Pull requests from forks never get a preview

A preview runs the pull request's code with your plan's resources, so a pull request from a fork is refused whatever the
settings say. There is no opt-in for it. The API refuses `{"forks": true}`.

## What a preview never gets

- None of the production app's variables or secrets. An Admin may list variables a preview runs with (below).
- No database reference, and no database from the platform.
- No traffic into your project: on Kubernetes a preview is denied every pod of the project's namespace that is not itself
  a preview (the database, your apps, the platform's pods there) and is left out of the project's private network.
- A preview can still reach the internet and the project's public database port. A database password or URL that an Admin
  shares into a preview therefore gives that pull request's code production data. Share none.

## Admin opt-ins and the shared-secret warning

Admins (not Developers) can widen what a preview gets. Each change is audited.

- **Preview variables** (Studio, Preview variables; `PUT .../previews/variables`). A preview starts with none of the app's
  variables. An Admin lists each one by name: shared from the app, or the preview's own literal or secret. A shared
  production secret is readable by the pull request's code, so Studio warns when you share one. An own secret is
  write-only: it is stored in the vault and never returned, shown or audited. Changes reach a preview at its next push.
- **Build-visible secrets** (`secrets`). Gives the preview's build the project's build-visible secrets. Every pull request
  of the repository then builds with them and its code can read them.
- **Public links** (`publicLinks`). Puts the preview link on the commit status of public repositories too.
- **API access** (`apiAccess`) is stored with the other opt-ins, but nothing applies it to app previews yet: a preview's
  address is not added to the project's CORS list.

Build arguments of the app reach preview builds, and a pull request's Dockerfile can print them. Never put a secret in a
build argument.

## Limits, lifetime and removal

- **Used and max.** A plan allows a number of live previews per project across all its apps (`maxAppPreviews`; the
  defaults are Free 1, Standard 3, Enterprise 10, editable by a platform admin in the plan table). Studio shows
  "used N of M"; the API read returns `used` and `max`. A preview that is still being removed keeps its slot until it
  is gone. A pull request that opens past the limit gets no preview: the commit status says why. The install
  has its own cap too (`APP_PREVIEWS_MAX`, default 50). A preview also needs room in the plan's CPU and memory budget and a
  verified account.
- **Lifetime.** A preview with no push for 14 days (`APP_PREVIEW_TTL_DAYS`) is removed by the sweep. Studio and the API
  show when. A removal that was left half done is picked up again by the sweep after 10 minutes. Removing an app, or
  suspending or deleting its project, removes its previews first.
- **By hand.** Developer and above can remove one preview now:
  - Studio: the Remove button on the preview, then confirm.
  - API: `GET /api/projects/{id}/apps/{app}/previews` lists them; `DELETE /api/projects/{id}/apps/{app}/previews/{previewId}`
    removes one (204). It answers 409 while that preview is already being removed, or while the app is being paused,
    resumed or deleted; try again shortly. The removal is audited.
  - MCP: `list_app_previews`, `set_app_preview_mode`, `remove_app_preview`. They call the same routes, so the same roles
    apply. No tool changes an opt-in or a variable: those stay with an Admin in Studio.
  A later push to the pull request makes the preview again.

## Who sees what

- Any member can list previews (names, links, status, commit, expiry) and read the settings.
- A Viewer sees preview variable names and kinds, never a value. So does a token that cannot write.
- Values of plain variables, logs and build output can hold secrets, so they need a Developer or above on a
  write-capable credential: a read-only token is refused app logs, function logs, database and audit logs, build logs and
  build-argument values (403, "this route requires a write-capable credential"), and the MCP `get_logs` tool is not
  offered on a read-only connection.
