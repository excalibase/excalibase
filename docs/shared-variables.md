# Shared variables

A project's **shared variables** are values several of its apps use, such as a
payment key or an API base URL. They live at the project level, beside its apps
and databases, and an app takes one **by naming it**.

Studio: the project's **Settings** page, section **Shared variables**. MCP:
`list_shared_variables`, `set_shared_variable`, `delete_shared_variable`. API:
`/api/projects/{projectId}/shared-variables/`. The section and the API exist
wherever apps are hosted, in Kubernetes and on a single Docker or Podman host.

## Use one in an app

Write `${{ shared.NAME }}` in the value of an app variable, the same `${{ ... }}`
form app templates use:

```
STRIPE_KEY = ${{ shared.STRIPE_KEY }}
DATABASE_URL = postgres://app:${{ shared.DB_PASS }}@db.internal/app
```

* **Nothing is added to an app that does not name a variable.** There is no
  implicit injection.
* **The app's own variable wins.** A shared variable never replaces or fills in
  an app variable of the same name; only the text `${{ shared.NAME }}` is
  replaced.
* A reference can sit anywhere in a value, and a value can hold several. A
  value that holds a reference is delivered to the container through the app's
  secret, never as a plain value of the workload.
* Other `${{ ... }}` text in a value is left as written.

## Use one in a server site

A **server-rendered site** (kind `server`) may name one in a runtime variable the same
way. Static sites have no runtime variables, and a site's **build variables**
(`build_env`) refuse the reference, because build output is public. A value that
names one is resolved at every publish, deploy or rollback, and bound to the Worker as
a secret; the site's deploys keep the reference, never the value. The Worker runs the
repository's code, so the value is as exposed as a server-visible secret. A name the
project does not have fails the publish. Site previews are static only, so they never
see one. See [sites-server-builds.md](sites-server-builds.md).

The value is read when the app **deploys or restarts**. Changing a shared
variable does not touch a running app; redeploy it to pick the change up.

A deploy that names a variable the project does not have **fails**, with the
app variable and the shared name in the message. It never starts with an empty
value in its place. A name that is not a valid variable name
(`${{ shared.my-key }}`) fails the same way.

## Who can do what

| Role | List names | See values | Create, replace, delete |
|------|-----------|-----------|--------------------------|
| Viewer | yes | no | no |
| Developer, Admin, Owner | yes | yes | yes |

These follow the IAM actions `project:GetSharedVariables` (names),
`project:ReadSharedVariableValues` (values) and `project:UpdateSharedVariables`
(write); the managed role policies carry them as in the table, and a custom
policy can grant or deny each one. A token that cannot write is given names
only, as with app variables. A project the caller cannot see answers 404; one
they can see but may not change answers 403.

## API

```bash
# names, and values for a Developer or above
curl -s -H "Authorization: Bearer $PAT" https://<host>/api/projects/<projectId>/shared-variables/
# create or replace
curl -s -X PUT -H "Authorization: Bearer $PAT" -H "Content-Type: application/json" \
  https://<host>/api/projects/<projectId>/shared-variables/STRIPE_KEY -d '{"value":"sk_live_..."}'
# delete
curl -s -X DELETE -H "Authorization: Bearer $PAT" https://<host>/api/projects/<projectId>/shared-variables/STRIPE_KEY
```

A name is letters, digits and underscores and does not start with a digit
(up to 128 characters). A value is up to the same length an app variable may
have. A project keeps at most 100. A write answers `{name, created}` and never
returns the value.

## MCP

`list_shared_variables` returns names only: a value never reaches the AI tool.
`set_shared_variable` takes the value through the conversation, so prefer the
Studio section for real secrets. `delete_shared_variable` removes one; an app
that still names it fails its next deploy.

## Storage, audit and removal

Each value is its own entry in the platform vault, under the project's prefix,
encrypted at rest the same way app secrets are; the platform database holds no
copy. Deleting the project removes them. Values are never written to logs.

Every create, replace and delete is written to the audit log
(`project.shared_variable.create`, `.update`, `.delete`) with the variable's
**name** and the actor, never the value.

Organisation-level variables are not part of this.

## Previews

A preview app never receives a shared variable. A preview variable whose value names `${{ shared.NAME }}` is refused when you save it, and a preview deploy whose variables still name one fails with that variable's name.
