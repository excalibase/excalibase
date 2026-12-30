# Access policies and service accounts (IAM)

Access to an organization's projects is decided by **policies**, as in AWS. A policy is a list of
allow and deny statements over actions and resources. The four fixed org roles (Owner, Admin,
Developer, Viewer) are now four built-in policies, and a person or a service account holds
policies, not a role. This page is the reference for the API, MCP, CI and the SDK. The model and its
decisions are in the knowledge repo (EXC-444).

> **Status.** `FEATURE_IAM` is **off in production**. While it is off, the routes under
> `/api/orgs/{orgId}/iam/` answer 404, the MCP policy and service account tools are not offered, and
> a service account key (`EXSK...`) is an unknown key. `FEATURE_IAMENFORCE` is also off by default,
> and while it is off the stored role still decides for people (see the table below). Do not write
> automation against these routes on the hosted platform until the flag is turned on.

## Switches

| Switch | What it does | Default |
|---|---|---|
| `FEATURE_IAM` | Mounts the `/api/orgs/{orgId}/iam/...` routes and the MCP policy and service account tools. Lets a service account key sign a request. | off |
| `FEATURE_IAMSHADOW` | After each request is answered, compares the answer with what the policies would have said and counts the difference. Changes no answer. | off |
| `FEATURE_IAMENFORCE` | Lets the policies answer for **people** before the handler runs, beside the old gates. A request must pass both. | off |

Service accounts are decided by their policies as soon as `FEATURE_IAM` is on. People are decided by the
stored role until `FEATURE_IAMENFORCE` is on. So with enforcement off:

- A custom policy attached to a person widens and narrows nothing. The person has their org role.
- A person who holds a policy with a deny, or only custom or project-scoped policies, has no
  member row. While enforcement is off they are not members of the org (404). They get their
  access the moment enforcement is on. `OPERATOR.md` has the rollout rules.

Set the switches with Helm `env.FEATURE_IAM` and the like, or in `.env` on a single host. They are read at
start-up, so a change needs a restart.

## Policy format

```json
{
  "version": 1,
  "statements": [
    { "effect": "allow", "actions": ["app:Deploy", "app:Get"], "resources": ["project/prj-abc123/database/proj-key0000001/app/web"] },
    { "effect": "deny",  "actions": ["database:*"],            "resources": ["*"] }
  ]
}
```

- `version` is `1`. No other version is understood.
- `effect` is `allow` or `deny`.
- `actions` is a list of patterns: an exact action (`app:Deploy`), a whole service (`app:*`) or `*`.
- `resources` is a list of patterns: `*`, an exact name, or a name ending in `/*`.
- Every field is required. An unknown field, a repeated field, a field in the wrong case, data after
  the document or an unknown action is refused with 400 and the reason.
- `platform:` actions can never be granted. `*` and `platform:*` do not match them.

**Deny always wins.** The rule is the same as in AWS:

1. If any statement of any policy the caller holds denies the action on the resource, the answer is no.
2. Otherwise, if any statement allows it, the answer is yes.
3. Otherwise the answer is no.

A deny in one policy beats an allow in another. The order of policies and statements does not matter.

### Limits

| Limit | Value |
|---|---|
| Statements per policy | 32 |
| Resources per statement | 100 |
| Resources per policy | 200 |
| Size of a policy document | 16 KB |
| Custom policies per org | 50 |
| Attachments held by one person or service account | 10 |
| Policy name | 1 to 128 characters |

### Examples

Deploy one app and read its deploys, nothing else. This is what a CI service account needs:

<!-- check:policy -->
```json
{
  "version": 1,
  "statements": [
    { "effect": "allow", "actions": ["app:Deploy", "app:Get", "app:ListDeploys"], "resources": ["project/prj-abc123/database/proj-key0000001/app/web"] }
  ]
}
```

Everything an Admin can do, except read or rotate database credentials. The deny wins over the allow:

<!-- check:policy -->
```json
{
  "version": 1,
  "statements": [
    { "effect": "allow", "actions": ["*"], "resources": ["*"] },
    { "effect": "deny", "actions": ["database:GetCredentials", "database:RotateCredentials"], "resources": ["*"] }
  ]
}
```

An Admin cannot write this policy: `"*"` includes Owner-only actions, and nobody can write a policy that
allows more than they hold (see [No escalation](#no-escalation)). An Owner can.

See one project, and read and deploy its apps. `project:Get` is checked on the project itself, and
`/*` never matches the project itself, so the project needs its own line:

<!-- check:policy -->
```json
{
  "version": 1,
  "statements": [
    { "effect": "allow", "actions": ["project:Get"], "resources": ["project/prj-abc123"] },
    { "effect": "allow", "actions": ["app:Get", "app:List", "app:ListDeploys", "app:Deploy"], "resources": ["project/prj-abc123/*"] }
  ]
}
```

Create the policy:

<!-- check:create-policy -->
```json
{
  "name": "ci-deploy-web",
  "document": {
    "version": 1,
    "statements": [
      { "effect": "allow", "actions": ["app:Deploy", "app:Get", "app:ListDeploys"], "resources": ["project/prj-abc123/database/proj-key0000001/app/web"] }
    ]
  }
}
```

```sh
curl -sS -X POST "https://app.excalibase.io/api/orgs/$ORG_ID/iam/policies/" \
  -H "Authorization: Bearer $EXCALIBASE_TOKEN" -H "Content-Type: application/json" -d @policy.json
```

The answer is 201 with `id` (`pol-...`), `name`, `managed: false`, `version`, `denyBearing` and the
stored `document`.

An edit (`PUT .../policies/{policyId}` with `{"document": {...}}`) makes the next version. A policy keeps
the same answer to "does it hold a deny": an edit cannot add the first deny to a policy or remove its last
one (409). Make a new policy instead. A policy that someone holds cannot be deleted (409).

## Resources

| Name | Meaning |
|---|---|
| `org` | The organization itself |
| `project/{prj}` | A project (a container of services). `{prj}` is the `prj-...` id |
| `project/{prj}/database/{key}` | One database of the project |
| `project/{prj}/database/{key}/app/{appId}` | An app. Same for `site/{siteId}`, `function/{fnId}`, `bucket/{name}` |

A name is slash-separated segments of letters, digits, `.`, `_` and `-`, each 1 to 64 characters. A segment
is never `.` or `..`. A pattern is one of:

- `*`: every resource.
- `X`: exactly `X`.
- `X/*`: everything under `X`, but not `X` itself and not a sibling that starts with the same letters
  (`project/prj-a/*` does not match `project/prj-ab/...`).

There is no wildcard anywhere else.

**Every route that works on one database is named under that database.** The route's project id picks the
database:

- `/api/projects/proj-key0000001/apps/web/deploy` (the database's internal key) or
  `/api/projects/db-public0001/apps/web/deploy` (its public id) are both
  `project/prj-abc123/database/proj-key0000001/app/web`.
- The `prj-...` container id cannot name a per-database route. Policies refuse it. Use the database id
  in the path, as `app: proj-abc123/web` in the deploy action does.
- Rows about the project itself (`project:Get`, `project:Delete`, `project:GetAccess`, adding a database)
  are named `project/{prj}`, whatever id the path uses. `database:Create` takes the container id.

When you write a policy, name a project by its `prj-...` id. Name a database by its public `db-...` id
or its internal key; the API stores the internal key. A project or database that is not in the org is
refused with 400, the same answer as one that does not exist, so a policy write does not tell you which
ids exist elsewhere. Apps, sites, functions and buckets are named by their id or name and are not looked up:
a name that is freed by a delete means whatever takes it next.

A deny of `database:Create` cannot sit on a database, because creating a database names the project: put
that deny on `project/{prj}`.

## Actions

An action is `<service>:<Verb>`. The list below is the code's action registry
(`server-go/internal/authz`), and a test holds this page equal to it. Every route's action is pinned in
`server-go/internal/routepolicy/testdata/actions.golden`.

"Lowest policy" is the first built-in policy that holds the action. Each higher policy holds
everything the lower ones do.

### org

| Lowest policy | Actions |
|---|---|
| ViewerAccess | `Get` |
| AdminAccess | `Update` |
| OwnerAccess | `Delete`, `TransferOwnership` |

### iam

| Lowest policy | Actions |
|---|---|
| ViewerAccess | `ListMembers` |
| AdminAccess | `CreateServiceAccount`, `CreateServiceAccountKey`, `DeleteServiceAccount`, `InviteMember`, `ListPolicies`, `ListServiceAccounts`, `ManageProjectMembers`, `RemoveMember`, `RevokeServiceAccountKey`, `UpdateMember`, `WritePolicy` |

### billing

| Lowest policy | Actions |
|---|---|
| ViewerAccess | `Get` |

### project

| Lowest policy | Actions |
|---|---|
| ViewerAccess | `Get`, `GetAccess`, `GetSharedVariables` |
| DeveloperAccess | `ListAiActivity`, `ReadSharedVariableValues`, `RevokeAiToken`, `UpdateSharedVariables` |
| AdminAccess | `Create`, `Delete`, `RevokeMemberAiToken` |
| OwnerAccess | `CancelDeletion`, `SetDeletionProtection` |
| none | `Estimate`, `List` |

### database

| Lowest policy | Actions |
|---|---|
| ViewerAccess | `Get`, `GetInfo`, `GetRealtime`, `ListSDKKeys` |
| DeveloperAccess | `CreateSDKKey`, `GetAuditConfig`, `GetAuditLogs`, `GetCors`, `GetEndpoint`, `GetLogs`, `GetPermissions`, `GetSSHTunnel`, `OpenSSHTunnel`, `RevokeSDKKey`, `RunAdvisors`, `SetFunctionPermission`, `SetPermission`, `SetRealtime`, `TrackFunction`, `UpdateCors`, `Wake` |
| AdminAccess | `AddToProject`, `Create`, `CreateLoginRole`, `CreateReadLogin`, `CreateServiceKey`, `Delete`, `EnableAudit`, `GetCredentials`, `ListSecrets`, `MajorUpgrade`, `ManageReplicas`, `Pause`, `Resize`, `Retry`, `RotateCredentials`, `SetCopies`, `SetMaintenanceWindow`, `SetParameters`, `SetServerless`, `SetSSHTunnel`, `UpdateEndpoint` |

### backup

| Lowest policy | Actions |
|---|---|
| AdminAccess | `Copy`, `DownloadRetained`, `List`, `ListRetained`, `Purge`, `Restore`, `RestoreRetained`, `Schedule`, `Snapshot`, `Trigger` |

### documentdb

| Lowest policy | Actions |
|---|---|
| ViewerAccess | `ListDeclaredCollections`, `Read` |
| DeveloperAccess | `CheckLiveCollections`, `Write` |
| AdminAccess | `DeclareCollections`, `ListUsers`, `ManageUsers`, `SetRealtime` |

The live check (`documentdb/live-check`) needs `documentdb:CheckLiveCollections`, not `documentdb:ListDeclaredCollections`: a custom policy that allows or denies it names the new action.

### schema

| Lowest policy | Actions |
|---|---|
| ViewerAccess | `GetAdvisors`, `Read`, `ReadRows`, `TestConnection` |
| DeveloperAccess | `ApplyMigration`, `CheckChange`, `ExplainSQL`, `Import`, `ListBackfills`, `ListMigrations`, `ManageRoles`, `RunBackfill`, `RunDDL`, `RunReadOnlySQL`, `RunSQL`, `WriteRows` |

### app

| Lowest policy | Actions |
|---|---|
| ViewerAccess | `Get`, `GetGit`, `GetNetwork`, `List`, `ListBuilds`, `ListDeploys`, `ListDomains`, `ListPreviews`, `ListRegistryCredentials`, `ListTemplates` |
| DeveloperAccess | `Build`, `Create`, `Delete`, `Deploy`, `DeployTemplate`, `GetBuild`, `GetDisk`, `GetLogs`, `ManageDomains`, `ManageGit`, `ManagePreviews`, `ManageRegistryCredentials`, `Pause`, `ReadEnvValues`, `ResizeDisk`, `SetSecrets`, `Update` |
| AdminAccess | `RotatePullCredential`, `SetNetwork`, `SetPreviewAccess`, `SetPreviewDatabase`, `SetPreviewVariables` |

### site

| Lowest policy | Actions |
|---|---|
| ViewerAccess | `Get`, `GetGit`, `GetLimits`, `List`, `ListBuilds`, `ListDeploys`, `ListDomains`, `ListPreviews` |
| DeveloperAccess | `Build`, `Create`, `Delete`, `DeleteEnv`, `Deploy`, `GetBuild`, `GetEnv`, `ListDeployTokens`, `ListSecrets`, `ManageDeployTokens`, `ManageDomains`, `ManageGit`, `ManagePreviews`, `Rollback`, `SetEnv`, `SetSecrets`, `Update` |
| AdminAccess | `SetPreviewAccess` |

### function

| Lowest policy | Actions |
|---|---|
| ViewerAccess | `List` |
| DeveloperAccess | `ApplySchema`, `Delete`, `Deploy`, `GetEgress`, `GetLogs`, `Invoke`, `ListSecrets`, `SetEgress`, `SetSecrets` |

### storage

| Lowest policy | Actions |
|---|---|
| ViewerAccess | `ListAccessKeys`, `ListBuckets`, `ReadObjects` |
| DeveloperAccess | `CreateBucket`, `DeleteBucket`, `SetBucketAccess`, `WriteObjects` |
| AdminAccess | `CreateAccessKey`, `RevokeAccessKey` |

### auth

| Lowest policy | Actions |
|---|---|
| DeveloperAccess | `GetHooks`, `GetProviders`, `GetSettings` |
| AdminAccess | `ListEndUsers`, `ManageEndUsers`, `ManageHooks`, `ManageProviders`, `SetSignUpPolicy`, `UpdateSettings` |

### monitoring

| Lowest policy | Actions |
|---|---|
| ViewerAccess | `GetActivity`, `GetAlerts`, `GetMetrics`, `GetSlowQueries` |
| DeveloperAccess | `CancelQuery`, `ResetSlowQueries` |
| AdminAccess | `EnableSlowQueries`, `ListLogDrains`, `ListMetricsKeys`, `ManageLogDrains`, `ManageMetricsKeys` |
| none | `ListAlerts` |

### self

| Lowest policy | Actions |
|---|---|
| none | `AcceptInvite`, `AcceptTerms`, `AddSSHKey`, `AskHelp`, `ChallengeSSHKey`, `ChangeEmail`, `ChangePassword`, `ConfirmSSHKey`, `CreateKey`, `CreateOrg`, `DeleteAccount`, `Get`, `GetTrust`, `ListKeys`, `ListOrgs`, `ListSSHKeys`, `ListSessions`, `ManageMFA`, `RevokeKey`, `RevokeSSHKey`, `RevokeSession`, `RotateKey`, `StartTrustVerify`, `VerifyEmail` |

### catalog

| Lowest policy | Actions |
|---|---|
| none | `Get` |

The rows marked `none` are not decided by a policy. They name routes that need no tenant: your own account
(`self`), the catalogs, the project list and estimate, and the alert list. A policy may name them, but no policy
decides them. The project list and the alert list are cut down to what the caller may see (see
[Lists](#lists)).

### platform

The `platform:` actions are staff actions on the admin console and its routes. They cannot be granted by a
policy, and `*` does not match them.

## Built-in policies

The four org roles are four built-in policies. They are read-only, they exist in every org, and
they are generated from the route table, so they hold exactly what each role held.

| Policy | Replaces | Holds |
|---|---|---|
| `ViewerAccess` | Viewer | Every action in the ViewerAccess rows of the tables above |
| `DeveloperAccess` | Developer | Viewer, plus the DeveloperAccess rows |
| `AdminAccess` | Admin | Developer, plus the AdminAccess rows |
| `OwnerAccess` | Owner | Admin, plus `org:Delete`, `org:TransferOwnership`, `project:CancelDeletion` and `project:SetDeletionProtection` |

Each holds its actions on `*`. List them with `GET /api/orgs/{orgId}/iam/policies/`; they come back with
`managed: true` and a `document` like any other policy.

- The member role routes still work (`PATCH /api/orgs/{orgId}/members/{userId}`). A role change swaps the
  member's org-wide built-in policy.
- A member change may name the role the caller saw in the member list (`seenRole`: `owner`, `admin`, `developer`,
  `viewer` or `custom`): in the body of the role `PATCH` and of the policy `POST`, in the query of the two
  `DELETE`s. A `custom` person's org-wide built-in policy can be named too: `custom`, a colon and the name of
  the policy, or nothing after the colon for none. When the person holds another role by then, the answer is
  409 and nothing is changed. Without it the change is made as before. Studio always sends it, except when
  someone leaves an organization.
- A person holds at most one org-wide built-in policy. Attaching a second one replaces the first.
- The accountable owner of an org keeps `OwnerAccess` and never gets a deny. The last Owner cannot be removed.

## Attaching a policy

An attachment is a policy and a scope. The scope is `*` (the whole org) or `project/{prj}` (that project
and everything in it). A scope limits what a policy's allow and its deny reach alike.

```sh
curl -sS -X POST "https://app.excalibase.io/api/orgs/$ORG_ID/iam/members/$USER_ID/policies/" \
  -H "Authorization: Bearer $EXCALIBASE_TOKEN" -H "Content-Type: application/json" \
  -d '{"policy": "pol-abc123", "scope": "project/prj-abc123"}'
```

The answer is 204. The policy is `DeveloperAccess` and the like, or the `pol-...` id of a custom policy.
Detach with `DELETE .../members/{userId}/policies/{policyId}?scope=project/prj-abc123`; the `scope` query
is required. A person who has not accepted an invite cannot be given a policy.

A member who holds nothing that reaches a project sees it as an outsider would: 404.

## Hidden is 404, denied is 403

| Case | Answer |
|---|---|
| The caller holds nothing in the org, or nothing that reaches the project the path names | 404 |
| The id does not resolve to a project or database of the org | 404 |
| The caller may see the project (`project:Get` on it) but the action is denied or not allowed | 403 |
| The caller may not see the project and the action is not allowed | 404 |
| A route on the org itself (`/api/orgs/{orgId}/...`) and the caller is a member without the action | 403 |
| The policies could not be read | 503 with `Retry-After` |

So a 403 never tells a stranger that a project exists. To let someone see a project but not use it, give
them `project:Get` on `project/{prj}` and nothing else.

Denying `project:Get` does not cut anyone off. A person who holds `*` and is denied `project:Get` on a project
can still do everything the allow reaches there (deploy an app, read credentials); the deny only changes what
a refused request is told, 404 where it would have been 403. To cut access to a project, deny `*` on the
project and on everything in it, since `/*` never matches the project itself:

<!-- check:cut-access -->
```json
{
  "version": 1,
  "statements": [
    { "effect": "deny", "actions": ["*"], "resources": ["project/prj-abc123", "project/prj-abc123/*"] }
  ]
}
```

Every action on that project then answers 404 to the person who holds it, as it would to an outsider.

A read that fails is never turned into an allow. A store that is down is a 503.

## Lists

With enforcement on, the project list, a project's service list and the alert list show only what the
caller may see: a database they may `database:Get`, and the alerts of a project they may `project:Get`
with `monitoring:GetAlerts` on its database. A policy read that fails is a 503, never a shorter list.

## No escalation

A caller cannot hand out more than they hold.

- To write a policy, edit one or attach one, the caller needs the `iam:` action and must hold everything the
  policy allows, on the same resources. The rule is strict: one statement of the caller's must cover
  each allow, and a deny of the caller's that might overlap refuses it (403).
- A policy that allows an Owner-only action (`org:Delete`, `org:TransferOwnership`,
  `project:CancelDeletion`, `project:SetDeletionProtection`, also through `*`, `org:*` or `project:*`) is for an Owner to write or attach.
- Editing a policy that has a deny and is held by someone is for an Owner.
- A caller cannot detach a deny that applies to themselves.
- Only an Owner changes or removes an Owner.

Stored policies are read on every request, so a detach, an edit or a revoked key applies to the next request
on every replica.

## Service accounts

A service account is a machine identity that belongs to one org. It is not a user: it has no password,
no sign-in, no email and no MFA. It holds policies as a person does, and it starts with none, so it can
do nothing.

The routes need `FEATURE_IAM`, Admin on the org, and for a write an unrestricted credential: a sign-in
session, or a personal access token or access key with no scopes and no project binding.

| Step | Request |
|---|---|
| Create | `POST /api/orgs/{orgId}/iam/service-accounts/` with `{"name": "ci-deploy"}`. The name is a lowercase slug of 2 to 40 characters (`a-z`, `0-9`, `-`, starting with a letter). 201 with `id` (`sa-...`) |
| Give it a policy | `POST .../service-accounts/{accountId}/policies/` with `{"policy": "pol-...", "scope": "*"}` |
| Make a key | `POST .../service-accounts/{accountId}/keys/` with `{"name": "github-actions", "expiresInDays": 90}` |
| Rotate | Make a second key, move the CI to it, then revoke the first |
| Revoke | `DELETE .../service-accounts/{accountId}/keys/{keyId}` |
| Stop it | `POST .../service-accounts/{accountId}/disable`; `.../enable` turns it back on |
| Delete it | `DELETE .../service-accounts/{accountId}`; its keys go with it |

The key answer is 201 with `keyId` (`EXSK...`), `serviceAccountId`, `name`, `status`, `expiresAt`, `createdBy`
and `secret`. **The `secret` is the whole bearer string, `EXSK<id>.<secret>`. It is shown once** and is never
listed again. The answer carries `Cache-Control: no-store`. Listing keys shows ids, names, expiry,
`lastUsed` and status, never a secret.

Key rules:

- `expiresInDays` is 1 to 365; the default is 90. Every key expires.
- An account has at most 2 active keys. A revoked or expired key frees its slot. That is why a rotation is:
  make the second key, switch over, revoke the first. There is no rotate route.
- An org holds at most 25 service accounts.
- A disabled account cannot be given a key (409), and its existing keys stop working while it is disabled.
- A key stops working while the owner of its org is suspended.

### A key acts with at most what its maker holds

The person who makes a key is its maker. The key never acts with more than the maker holds.

- To make a key, or to give the account a policy, the maker must hold everything the account holds
  (403 if not). An account at owner level is for an Owner.
- When what the maker holds shrinks below what the account holds, the keys they made for it are
  revoked in the same change.
- When the maker's user is deleted, their keys are revoked.
- When the maker is suspended or inactive, their keys are refused until they are active again. They are not
  revoked. The key list shows `makerSuspended` for them.
- An edit of a policy the account holds is judged the same way for every maker of a live key.

### What a service account key may call

A key is sent as `Authorization: Bearer EXSK<id>.<secret>`. A key that does not verify is a request with no
credential (401). Failed attempts from one network share a budget; when it is spent the answer is 429.

A service account can call only the routes marked for it, and only in its own org:

| Method | Route | Action |
|---|---|---|
| POST | `/api/projects/{projectId}/apps/{appId}/deploy` | `app:Deploy` |
| POST | `/api/projects/{projectId}/apps/{appId}/deploys/{deployId}/redeploy` | `app:Deploy` |
| POST | `/api/projects/{projectId}/sites/{siteId}/deploy` | `site:Deploy` |
| POST | `/api/projects/{projectId}/functions/` | `function:Deploy` |
| GET | `/api/auth/me` | `self:Get` |
| GET | `/api/postgres/catalog` | `catalog:Get` |
| GET | `/api/mysql/catalog` | `catalog:Get` |
| GET | `/api/tiers/` | `catalog:Get` |
| GET | `/api/notices/active` | `catalog:Get` |

It can also call the reads of one project: its info and services, schema browsing, metrics, apps, sites,
functions, storage listings, alerts and DocumentDB browsing. The whole list is
`server-go/internal/routepolicy/service_account_routes.go`. It cannot read `GET .../access/`.

Every other route answers 403 `a service account may not call this endpoint`, before any handler runs.
That includes creating a project, members, IAM, credentials and schema writes. A project of another org
is answered 404, and a denied action is 403 `insufficient permissions`.

## Using a key from CI

Make the account and the key once, as an Admin, with `FEATURE_IAM` on.

```sh
API=https://app.excalibase.io/api
AUTH="Authorization: Bearer $EXCALIBASE_TOKEN"

# 1. the account
curl -sS -X POST "$API/orgs/$ORG_ID/iam/service-accounts/" -H "$AUTH" -H "Content-Type: application/json" \
  -d '{"name": "ci-deploy"}'                                  # -> {"id": "sa-...", ...}

# 2. what it may do: create the policy from "Examples", then attach it
curl -sS -X POST "$API/orgs/$ORG_ID/iam/service-accounts/$SA_ID/policies/" -H "$AUTH" -H "Content-Type: application/json" \
  -d '{"policy": "pol-abc123", "scope": "*"}'                 # -> 204

# 3. the key (the secret is in this answer only)
curl -sS -X POST "$API/orgs/$ORG_ID/iam/service-accounts/$SA_ID/keys/" -H "$AUTH" -H "Content-Type: application/json" \
  -d '{"name": "github-actions", "expiresInDays": 90}'        # -> {"keyId": "EXSK...", "secret": "EXSK....", ...}
```

Put the `secret` value in the repository's secrets as `EXCALIBASE_KEY` (Settings, Secrets and variables,
Actions). Never commit it and never print it.

GitHub Actions, with the deploy action. The action sends its `token` input as a bearer string and does not look
at the prefix, so a service account key works there:

```yaml
name: deploy
on:
  push:
    branches: [main]
jobs:
  deploy:
    runs-on: ubuntu-latest
    steps:
      - uses: excalibase/deploy-action@v1
        with:
          app: proj-key0000001/web          # <database id>/<app id>
          image: ghcr.io/acme/web@${{ vars.IMAGE_DIGEST }}
          token: ${{ secrets.EXCALIBASE_KEY }}
```

The first part of `app` is the database id, because the route is per database; the `prj-...` container id
is refused. The same call with `curl`, for any other CI:

```sh
curl --fail-with-body -sS -X POST "https://app.excalibase.io/api/projects/$DATABASE_ID/apps/$APP_ID/deploy?wait=true" \
  -H "Authorization: Bearer $EXCALIBASE_KEY" -H "Content-Type: application/json" \
  -d "{\"image\":\"$IMAGE\",\"commitSha\":\"$COMMIT_SHA\"}"
```

The deploy action's own README still says its `token` is a personal access token. A key expires, so
plan its rotation: make the second key before `expiresAt`, update the secret, then revoke the first.

How to read the answers: 401 means the key is refused (revoked, expired, account disabled, maker
gone). 403 means the key is good and its policies do not allow the call. 404 means the project is not in the
key's org, or its policies do not let it see the project.

## Access keys with a policy

A person's access key (`EXCK...`, from `POST /api/auth/tokens`) can carry one custom policy of one org. The
key then acts as its owner, narrowed by that policy: a call is allowed only when the owner's policies **and**
the key's policy both allow it. A key never does more than its owner, whatever its policy says.

```sh
curl -sS -X POST "$API/auth/tokens" -H "$AUTH" -H "Content-Type: application/json" \
  -d '{"name": "deploy-web", "scopes": ["write"], "expiresIn": "30d", "policyId": "pol-abc123"}'
# -> {"accessKeyId": "EXCK...", "secretAccessKey": "...", "token": "EXCK....", "policyId": "pol-abc123", ...}
```

It needs `FEATURE_ACCESSKEYS` and `FEATURE_IAMENFORCE` on (400 while either is off). The rules:

- **One org.** The key works only in the org its policy belongs to. Anywhere else it is an outsider (404),
  even where its owner is a member. Routes that name no org or project (`/api/auth/me`) still answer, and
  lists (`GET /api/projects`, `GET /api/provision/`, `GET /api/alerts/`) show only what both policies reach in
  that org. A key bound to a project (`projectId`) must name a project of the policy's org (400 otherwise).
- **Custom policies only.** A built-in policy cannot be a key policy (400). Copy it into a custom policy and
  use that. A policy of an org you are not in is answered like one that does not exist (404).
- **Kept on rotation.** `POST /api/auth/tokens/{keyId}/rotate` gives the new key the same policy. During a
  rolling upgrade, a pod of an earlier release cannot rotate a key with a policy: the database refuses it,
  rather than let it write the new key without one.
- **Never wider.** A key with a policy may mint, rotate and revoke only keys with that same policy. A mint
  that names no policy gets the caller's own. It cannot touch a key without a policy or with another one
  (403), and like any narrowed credential it cannot change IAM.
- **Dies with its policy.** Deleting a policy that active keys carry is refused with 409 and their IDs in
  `keyIds`; revoke them first. The database deletes any key whose policy is deleted another way, so a key
  never outlives its policy as a full key.
- **Leaving the org revokes it.** When the owner no longer holds anything in the org, their keys with that
  org's policies are revoked in the same change. A mint or rotation racing the leave either lands first and
  is revoked by it, or lands after and is refused.
- **Off means refused.** While `FEATURE_IAMENFORCE` is off, a key with a policy is refused on every route
  (403), because only the policies can honour it. A release without key policies refuses it too (401).

`GET /api/auth/tokens` shows `policyId` for each key that has one.

## Removing a member or lowering a role

Their sign-in and own access keys stop working for the organization, or are cut down to the new role, at once.
Invites they sent that they may no longer send are cancelled in the same change.
Nobody can invite with, or change a member to, a role that allows more than they may do themselves.

Secret keys and database passwords they may have copied keep working until you revoke the keys (the project's
**API keys** page) and reset the passwords (**Reset password**).
Database logins and DocumentDB users they created keep their own passwords: change or delete those too. Also look at
the other things they could set up, for example log drains, sign-in redirect addresses and deployed code.

## API routes

All of these are under `/api/orgs/{orgId}/iam/`, need `FEATURE_IAM` on (404 while off) and need Admin on the
org. Writes refuse a narrowed credential.

| Method | Path | Action |
|---|---|---|
| GET | `/api/orgs/{orgId}/iam/actions` | `iam:ListPolicies` |
| GET | `/api/orgs/{orgId}/iam/policies/` | `iam:ListPolicies` |
| POST | `/api/orgs/{orgId}/iam/policies/` | `iam:WritePolicy` |
| GET | `/api/orgs/{orgId}/iam/policies/{policyId}` | `iam:ListPolicies` |
| PUT | `/api/orgs/{orgId}/iam/policies/{policyId}` | `iam:WritePolicy` |
| DELETE | `/api/orgs/{orgId}/iam/policies/{policyId}` | `iam:WritePolicy` |
| GET | `/api/orgs/{orgId}/iam/policies/{policyId}/holders` | `iam:ListPolicies` |
| GET | `/api/orgs/{orgId}/iam/members/{userId}/policies/` | `iam:ListPolicies` |
| POST | `/api/orgs/{orgId}/iam/members/{userId}/policies/` | `iam:UpdateMember` |
| DELETE | `/api/orgs/{orgId}/iam/members/{userId}/policies/{policyId}` | `iam:UpdateMember` |
| GET | `/api/orgs/{orgId}/iam/service-accounts/` | `iam:ListServiceAccounts` |
| POST | `/api/orgs/{orgId}/iam/service-accounts/` | `iam:CreateServiceAccount` |
| GET | `/api/orgs/{orgId}/iam/service-accounts/{accountId}` | `iam:ListServiceAccounts` |
| DELETE | `/api/orgs/{orgId}/iam/service-accounts/{accountId}` | `iam:DeleteServiceAccount` |
| POST | `/api/orgs/{orgId}/iam/service-accounts/{accountId}/disable` | `iam:UpdateMember` |
| POST | `/api/orgs/{orgId}/iam/service-accounts/{accountId}/enable` | `iam:UpdateMember` |
| GET | `/api/orgs/{orgId}/iam/service-accounts/{accountId}/keys/` | `iam:ListServiceAccounts` |
| POST | `/api/orgs/{orgId}/iam/service-accounts/{accountId}/keys/` | `iam:CreateServiceAccountKey` |
| DELETE | `/api/orgs/{orgId}/iam/service-accounts/{accountId}/keys/{keyId}` | `iam:RevokeServiceAccountKey` |
| GET | `/api/orgs/{orgId}/iam/service-accounts/{accountId}/policies/` | `iam:ListServiceAccounts` |
| POST | `/api/orgs/{orgId}/iam/service-accounts/{accountId}/policies/` | `iam:UpdateMember` |
| DELETE | `/api/orgs/{orgId}/iam/service-accounts/{accountId}/policies/{policyId}` | `iam:UpdateMember` |

The member routes (`/api/orgs/{orgId}/members/...`) are unchanged and have their own actions:
`iam:ListMembers`, `iam:InviteMember`, `iam:UpdateMember` and `iam:RemoveMember`.

Answers: 400 for a bad document, name, scope or body; 401 without a credential; 403 for a change the
caller may not make (more than they hold, owner-level power, a deny on themselves); 404 for an org the
caller is not in or a thing that is not there; 409 for a name in use, a policy that is still held or that
active access keys carry (with their `keyIds`), a limit reached, an attachment that already exists or a
disabled account.

## MCP tools

With `FEATURE_IAM` on, an MCP connection has 16 tools for policies and service accounts. A connection
limited to one project (`?project=`) refuses them, because policies belong to the org. A read-only connection
is offered only the read tools. MCP takes a personal access token or an access key; a service account key is
refused. MCP still never manages members or personal tokens.

Each tool is one call into the routes above, with the caller's own credential, so the route's action and the
no-escalation rules apply. `org_id` is the `orgId` that `list_projects` returns.

| Tool | Route | Action | Asks first |
|---|---|---|---|
| `list_iam_policies` | `GET /api/orgs/{orgId}/iam/policies/` | `iam:ListPolicies` | no |
| `get_iam_policy` | `GET /api/orgs/{orgId}/iam/policies/{policyId}` | `iam:ListPolicies` | no |
| `create_iam_policy` | `POST /api/orgs/{orgId}/iam/policies/` | `iam:WritePolicy` | yes |
| `edit_iam_policy` | `PUT /api/orgs/{orgId}/iam/policies/{policyId}` | `iam:WritePolicy` | yes |
| `delete_iam_policy` | `DELETE /api/orgs/{orgId}/iam/policies/{policyId}` | `iam:WritePolicy` | yes |
| `list_service_accounts` | `GET /api/orgs/{orgId}/iam/service-accounts/` | `iam:ListServiceAccounts` | no |
| `list_service_account_keys` | `GET /api/orgs/{orgId}/iam/service-accounts/{accountId}/keys/` | `iam:ListServiceAccounts` | no |
| `list_service_account_policies` | `GET /api/orgs/{orgId}/iam/service-accounts/{accountId}/policies/` | `iam:ListServiceAccounts` | no |
| `create_service_account` | `POST /api/orgs/{orgId}/iam/service-accounts/` | `iam:CreateServiceAccount` | yes |
| `delete_service_account` | `DELETE /api/orgs/{orgId}/iam/service-accounts/{accountId}` | `iam:DeleteServiceAccount` | yes |
| `disable_service_account` | `POST /api/orgs/{orgId}/iam/service-accounts/{accountId}/disable` | `iam:UpdateMember` | yes |
| `enable_service_account` | `POST /api/orgs/{orgId}/iam/service-accounts/{accountId}/enable` | `iam:UpdateMember` | yes |
| `create_service_account_key` | `POST /api/orgs/{orgId}/iam/service-accounts/{accountId}/keys/` | `iam:CreateServiceAccountKey` | yes |
| `revoke_service_account_key` | `DELETE /api/orgs/{orgId}/iam/service-accounts/{accountId}/keys/{keyId}` | `iam:RevokeServiceAccountKey` | yes |
| `attach_service_account_policy` | `POST /api/orgs/{orgId}/iam/service-accounts/{accountId}/policies/` | `iam:UpdateMember` | yes |
| `detach_service_account_policy` | `DELETE /api/orgs/{orgId}/iam/service-accounts/{accountId}/policies/{policyId}` | `iam:UpdateMember` | yes |

**Every change asks twice, always.** The confirmation is not a switch. The first call changes nothing and
answers `confirmationRequired: true`, `nothingChanged: true`, `wouldDo` (what the change does),
`confirmationToken` and `expiresInSeconds` (300). The answer tells the agent to put `wouldDo` to the user and to
call again only on a yes, with the same arguments and `confirmation_token` set. The token:

- works once and for five minutes;
- is bound to the caller, the tool, the org and the exact request, so a token shown for one policy
  document, key name or lifetime is not good for another;
- does not replace the route's own check: the second call is judged by what the caller holds.

`create_service_account_key` answers with the secret once. The audit entry of an IAM tool call never holds its
arguments or its answer, so the secret is in no log.

## SDK

`@excalibase/sdk` has nothing for policies, service accounts or their keys. It is the data-plane SDK
(GraphQL, REST, end-user auth, realtime, storage, functions) and does not call the control plane's `/api/orgs`
routes. Use the HTTP routes above or the MCP tools.

## Studio

With `FEATURE_IAM` on, an Owner or Admin sees an **Access** tab on the org page with
two sections: *Access policies* (the built-in and custom policies, a policy editor and who holds each) and
*Service accounts* (create, disable, keys and their policies). Each member row has a policies panel to attach
and detach policies at the org or at one project. A new key's secret is shown once with a notice and is not
kept by the page.
