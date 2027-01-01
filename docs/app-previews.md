# Previews of container apps (EXC-660)

A preview runs a pull request's code as a small container of its own, at its own link, so a change can be tried before
it is merged. Previews are on where git builds of apps are set up, because a preview is built from the app's
connected repository (see [`OPERATOR.md`](../OPERATOR.md) section 6.5f for the settings), and the apps have a domain
(`APP_DOMAIN`). Without git builds the server answers 404 on every route below; an install with no apps domain has
nowhere to serve a preview, so previews stay off there and the server logs it at start.

Previews work on Kubernetes and on a single Docker or Podman host, with the same limits, links and removal. On Kubernetes
the network rules below need Cilium; on a single host a preview runs on a network of its own, apart from the project's
database and apps. The operator view of the same feature is in [`OPERATOR.md`](../OPERATOR.md) section 6.5f.

## What a preview is

- One per open pull request of the repository an app is connected to. A push to the pull request builds again and
  keeps the same preview and the same link; closing or merging the pull request removes the preview, and so does
  disconnecting the app from its repository, and so does uninstalling the GitHub App or taking the repository off it. Only an app with a web address can have previews: an internal app, or one with no port, never gets one.
- It starts the way its app starts (same port and health check) on the smallest tier, one replica. It gets no disk, no
  pre-deploy command and no database reference from the app.
- The app's own deploy is never touched. A preview is a hidden app of the project: it is not in the app list and does not
  count toward the plan's app limit, but it does count toward the preview limit (below).
- Its address is `https://pv-<26 random characters>-<the project id without its proj- prefix>.<apps domain>`. The random
  part is 128 bits, so the link cannot be guessed; anyone who has the link can open the preview, so treat it like a
  secret link. Previews are not behind a sign-in. Every response from a preview host carries `X-Robots-Tag: noindex, nofollow`, set at the edge, so it replaces whatever the preview's own code sends. It is set for every answer, the proxy's own redirect, refusal and error pages included.
- A preview is ready, and gets its link and the "Preview deployed" status, only once its deploy is healthy. Until then it is
  building. A deploy that fails its health check makes the preview failed, with the reason, and the commit status says failed. The wait survives a platform restart: the deploy is recorded on the build, and the next replica to start picks the wait up again, counting its time limit from when the build finished.
- The pull request's commit shows a status check named `excalibase/preview: <app name>` with the outcome. The link is
  put on the check for private repositories; for public ones only when the Admin opts in to public links.

## Turn previews on

Per app, in Studio (container page, Previews) or through the API or MCP:

| Mode | Meaning |
|---|---|
| `off` | No pull request gets a preview. The default for a connected app. |
| `pull-requests` | Each open pull request from the same repository gets one. |

Developer and above set the mode (`PUT /api/projects/{id}/apps/{app}/previews/mode` with `{"mode":"pull-requests"}`).
Turning previews off stops new ones; the previews that exist go when their pull request closes, when the sweep reaches them, or when you remove them by hand.

## Pull requests from forks never get a preview

A preview runs the pull request's code with your plan's resources, so a pull request from a fork is refused whatever the
settings say. There is no opt-in for it. The API refuses `{"forks": true}`.

## What a preview never gets

- None of the production app's variables or secrets. An Admin may list variables a preview runs with (below).
- No database reference, and no database login, unless an Admin turns on database access (below).
- No traffic into your project: on Kubernetes a preview is denied every pod of the project's namespace that is not itself
  a preview (the database, your apps, the platform's pods there) and is left out of the project's private network.
  On a single host a preview is on a network of its own with the project's other previews and the edge, and the database
  and your apps are not on it.
- A preview can still reach the internet and the project's public database port. A database password or URL that an Admin
  shares into a preview therefore gives that pull request's code production data. Share none.
  Database access (below) is the one way to give a preview data, and it is read-only.

## Admin opt-ins and the shared-secret warning

Admins (not Developers) can widen what a preview gets. Each change is audited.

- **Preview variables** (Studio, Preview variables; `PUT .../previews/variables`). A preview starts with none of the app's
  variables. An Admin lists each one by name: shared from the app, or the preview's own literal or secret. A shared
  production secret is readable by the pull request's code, so Studio warns when you share one. An own secret is
  write-only: it is stored in the vault and never returned, shown or audited. Changes reach a preview at its next push.
- **Database access** (Studio, Database access for previews; `PUT .../previews/database` with `{"enabled": true}`). Off
  until an Admin turns it on, per app. Previews run code from pull requests, so with it on that code could read all data
  the project's read-only login can read; Studio says so before you confirm. Each preview then gets `DATABASE_URL`, a
  secret holding a login of its own: a member of the project's read-only login (`excalibase_reader`), never the owner's or
  the app's. The login is made at each preview deploy with a new password, starts every session read-only, has a
  connection limit of 5 and is refused any schema change by the same DDL trigger as the reader. It is dropped, with its
  open sessions, when the preview is removed by any route (pull request closed, idle sweep, project stop or delete, app
  delete, Remove in Studio or the API), and for every preview of the app when the option is turned off. A preview is
  taken off the database's network first and whether or not the database answers. A database that is stopped when a
  preview or its project is removed does not keep the removal from finishing: the sweep drops the login when the database
  runs again, and also for a preview whose app has the option off but still holds a login. A login that fails to drop
  keeps the removal pending until a later pass drops it. On Kubernetes no login is made until the database server
  reports that it has loaded the access rules that keep the login to the project's database.
  **What read-only means.** The login holds SELECT and nothing else, so an INSERT, UPDATE, DELETE, TRUNCATE or schema
  change is refused even if the code turns the session's read-only setting off. The limit is functions: a function
  marked `SECURITY DEFINER` runs with its owner's rights, and a preview may call any function it is allowed to run, so
  pull request code can change data through every such function in the project. Where the database has a replica
  (Kubernetes, two or more copies) the preview's `DATABASE_URL` points at the replica and no write is possible at all; on
  one copy, and on a single host, it points at the primary and the limit holds. Turn the option on only when you accept
  that. Postgres only: a MySQL or DocumentDB project is refused with a message, and so is
  a Postgres project with no read-only login yet (add it in the database settings first). A preview variable named
  `DATABASE_URL` is refused while this is on. On Kubernetes the preview's pods may reach the database pods on 5432 and no
  other pod of the project. On a single host the database joins the project's previews' network while any preview of the
  project may read it, so every preview of that project can reach its port, though only these previews hold a login.
  Every change of the setting is audited (`app_preview.database.update`); the setting is read-only for MCP, which shows
  `databaseRead` and cannot change it.
- **Build-visible secrets** (`secrets`). Gives the preview's build the project's build-visible secrets. Every pull request
  of the repository then builds with them and its code can read them.
- **Public links** (`publicLinks`). Puts the preview link on the commit status of public repositories too.
- **API access** (`apiAccess`). Once a preview has deployed, its exact address (`https://pv-...`, never a wildcard) is
  added to the project's CORS list, so the pull request's code can call the project's API from a browser. The address is
  taken off when the preview is removed by any route, and for every preview of the app when the option is switched off
  (the previews keep running). Turning it on reaches a preview at its next deploy, which reads the setting as it is then (a build queued before an
  Admin switched it off does not take it). If the address cannot be listed, the preview still runs and its commit status
  says "API access was not applied". A sweep pass also takes back any address whose preview no longer exists.
  Each preview in the list carries `apiAccess` (`applied` or `not applied`: whether its address is on the project's CORS
  list now, from one read of that list); Studio shows it beside each preview while the opt-in is on. The list is
  left without the field if the CORS list cannot be read. The CORS origins API refuses an owner key (`appId`) that starts
  with `app-preview-`, which belongs to previews. Pull requests from forks never get one.

Build arguments of the app reach preview builds, and a pull request's Dockerfile can print them. Never put a secret in a
build argument.

## Limits, lifetime and removal

- **Used and max.** A plan allows a number of live previews per project across all its apps (`maxAppPreviews`; the
  defaults are Free 1, Standard 3, Enterprise 10, editable by a platform admin in the plan table). Studio shows
  "N of M previews in use across the project"; the API read returns `used` and `max`. Every preview row counts, a
  failed one and one still being removed included, until it is gone. A pull request that opens past the limit gets no
  preview: the commit status says why. The install has its own cap too (`APP_PREVIEWS_MAX`, default 50). Where
  `FEATURE_PLANBUDGET` is on (the cloud) a preview also needs room in the plan's CPU and memory budget, and where
  `FEATURE_LIMITEDTRIAL` is on it needs a verified account.
- **Lifetime.** A preview with no push for 14 days (`APP_PREVIEW_TTL_DAYS`) is removed by the next sweep pass. Studio and
  the API show when. The sweep runs every 15 minutes and takes up to 50 previews a pass. A removal that was left half
  done is picked up again once it is 10 minutes old, at the next pass, so it can take 10 to 25 minutes. Deleting an
  app removes its previews first. Suspending or deleting a project removes them after its apps stop.
- **By hand.** Developer and above can remove one preview now:
  - Studio: the Remove button on the preview, then confirm.
  - API: `GET /api/projects/{id}/apps/{app}/previews` lists them; `DELETE /api/projects/{id}/apps/{app}/previews/{previewId}`
    removes one (204). It answers 409 while that preview is already being removed, or while the preview's own container is
    being paused, resumed or deleted; try again shortly. The removal is audited. Disconnecting the app removes all its
    previews first through this same teardown (audited as `app_git.disconnect`); if one cannot be removed the
    disconnect fails and can be retried.
  - MCP: `list_app_previews`, `set_app_preview_mode`, `remove_app_preview`. They call the same routes, so the same roles
    apply. No tool changes an opt-in or a variable: those stay with an Admin in Studio.
  A later push to the pull request makes the preview again.

## Who sees what

- Any member can list previews (pull request number, link, status, commit, expiry) and read the settings.
- A Viewer sees preview variable names and kinds, never a value. So does a token that cannot write.
- Logs can hold secrets, so they need a Developer or above on a write-capable credential. A read-only token is refused
  with a 403 ("this route requires a write-capable credential") on app logs, function logs, database logs, audit logs
  and build logs, and the MCP `get_logs` tool is not offered on a read-only connection.
- Plain variable values and build-argument values are not refused but left out of the answer for a Viewer and for a
  read-only token.
