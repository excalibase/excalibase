#!/usr/bin/env python3
"""Platform smoke (EXC-813): sign in, make a database through the normal API, query it through
the engine, delete it. Safe against a live install: it never calls /api/admin/*, works only in its
own org, deletes only what this run created, and always cleans up. Standard library only.

  SMOKE_PASSWORD_FILE=/path/to/password python3 scripts/prod-smoke/smoke.py

Settings (environment): SMOKE_BASE_URL (default https://app.excalibase.io), SMOKE_USERNAME
(default admin), SMOKE_PASSWORD_FILE or SMOKE_PASSWORD, SMOKE_ORG_SLUG (default smoke),
SMOKE_ORG_NAME, SMOKE_API_URL (default: apiUrl of /api/config), SMOKE_READY_TIMEOUT and
SMOKE_DELETE_TIMEOUT (seconds). Exit 0 on success; otherwise 1 with one FAIL line on stderr
(2 when the settings are wrong).
"""
import json
import os
import secrets
import signal
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

LOCAL_HOSTS = ("127.0.0.1", "localhost", "[::1]")
CONTAINERS_FEATURE = "projectcontainers"
JSON = "application/json"


class SmokeError(Exception):
    """A step failed; the message is the one line the operator reads."""


class Refused(SmokeError):
    """The run declined to delete something it did not create in its own org."""


class Http:
    """JSON over HTTP with the secrets scrubbed from anything that is printed."""

    def __init__(self, hidden, sleep=time.sleep):
        self.hidden, self.sleep = hidden, sleep

    def scrub(self, text):
        for value in self.hidden:
            if value:
                text = text.replace(value, "***")
        return text

    def call(self, method, url, body=None, token=None, prefer=None):
        headers = {"Accept": JSON}
        data = None
        if body is not None:
            data, headers["Content-Type"] = json.dumps(body).encode(), JSON
        if token:
            headers["Authorization"] = "Bearer " + token
        if prefer:
            headers["Prefer"] = prefer
        attempts = 3 if method == "GET" else 1
        for attempt in range(attempts):
            try:
                with urllib.request.urlopen(urllib.request.Request(url, data=data, method=method, headers=headers), timeout=60) as res:
                    return res.status, self.parse(res.read())
            except urllib.error.HTTPError as err:
                return err.code, self.parse(err.read())
            except (urllib.error.URLError, TimeoutError, ConnectionError) as err:
                if attempt == attempts - 1:
                    raise SmokeError(f"{method} {urllib.parse.urlsplit(url).path} unreachable: {self.scrub(str(err))}") from err
                self.sleep(2)

    @staticmethod
    def parse(raw):
        text = raw.decode("utf-8", "replace")
        try:
            return json.loads(text)
        except ValueError:
            return text


def describe(body):
    if isinstance(body, dict):
        return str(body.get("error") or body.get("message") or body.get("failureMessage") or body)[:200]
    return str(body)[:200]


class Smoke:
    def __init__(self, base, username, password, org_slug, org_name, api_url="", ready_timeout=900,
                 delete_timeout=600, sleep=time.sleep, clock=time.monotonic, out=print):
        self.base = base.rstrip("/")
        self.username, self.password = username, password
        self.org_slug, self.org_name = org_slug, org_name
        self.api_url = api_url.rstrip("/")
        self.ready_timeout, self.delete_timeout = ready_timeout, delete_timeout
        self.sleep, self.clock, self.out = sleep, clock, out
        self.hidden = [password]
        self.http = Http(self.hidden, sleep)
        self.run_id = "smoke-" + secrets.token_hex(4)
        self.token = self.user_id = self.org_id = ""
        self.containers = False
        self.container_id = self.database_id = ""
        self.created = {}  # id -> kind, everything this run made in its own org

    # --- plumbing -------------------------------------------------------------------------
    def secret(self, value):
        self.hidden.append(value)
        return value

    def api(self, method, path, body=None, prefer=None, token=None):
        return self.http.call(method, self.base + path, body, token or self.token, prefer)

    def step(self, name, action):
        started = self.clock()
        try:
            result = action()
        except SmokeError as err:
            self.out(f"FAIL {name} ({self.clock() - started:.1f}s)")
            raise SmokeError(f"{name}: {err}") from err
        self.out(f"PASS {name} ({self.clock() - started:.1f}s)")
        return result

    def expect(self, status, body, ok, what):
        if status not in ok:
            raise SmokeError(f"{what} answered {status}: {describe(body)}")
        return body

    def poll(self, timeout, probe):
        deadline = self.clock() + timeout
        while True:
            result = probe()
            if result is not None:
                return result
            if self.clock() >= deadline:
                raise SmokeError(f"timed out after {timeout}s")
            self.sleep(5)

    # --- steps ----------------------------------------------------------------------------
    def read_config(self):
        status, body = self.api("GET", "/api/config", token="")
        self.expect(status, body, (200,), "GET /api/config")
        self.containers = bool((body.get("features") or {}).get(CONTAINERS_FEATURE))
        self.api_url = self.api_url or str(body.get("apiUrl") or "").rstrip("/")
        if not self.api_url:
            raise SmokeError("no engine address: /api/config has no apiUrl and SMOKE_API_URL is not set")
        return "containers " + ("on" if self.containers else "off")

    def sign_in(self):
        req = urllib.request.Request(self.base + "/api/auth/login", method="POST",
                                     data=json.dumps({"username": self.username, "password": self.password}).encode(),
                                     headers={"Content-Type": JSON, "X-Return-Session-Token": "true"})
        try:
            with urllib.request.urlopen(req, timeout=60) as res:
                status, body = res.status, Http.parse(res.read())
        except urllib.error.HTTPError as err:
            status, body = err.code, Http.parse(err.read())
        except (urllib.error.URLError, TimeoutError) as err:
            raise SmokeError(f"sign-in unreachable: {self.http.scrub(str(err))}") from err
        self.expect(status, body, (200,), "sign-in")
        token = next((body[key] for key in ("token", "accessToken", "sessionToken", "access_token") if isinstance(body, dict) and body.get(key)), "")
        if not token:
            raise SmokeError("sign-in answered without a session token")
        self.token = self.secret(token)
        status, me = self.api("GET", "/api/auth/me")
        self.user_id = str(self.expect(status, me, (200,), "GET /api/auth/me").get("id") or "")

    def own_org(self):
        """Reuse the org this account created for smoke runs, or create it. Never another org."""
        status, orgs = self.api("GET", "/api/orgs/")
        self.expect(status, orgs, (200,), "GET /api/orgs/")
        for org in orgs if isinstance(orgs, list) else []:
            if org.get("slug") == self.org_slug:
                if self.user_id and org.get("ownerId") != self.user_id:
                    raise SmokeError(f"org '{self.org_slug}' exists but this account did not create it; set SMOKE_ORG_SLUG to a free slug")
                self.org_id = org["id"]
                return "reused " + self.org_slug
        status, body = self.api("POST", "/api/orgs/", {"name": self.org_name, "slug": self.org_slug})
        if status == 409:
            raise SmokeError(f"cannot create org '{self.org_slug}' ({describe(body)}); use a dedicated account for smoke runs (SMOKE_USERNAME)")
        self.org_id = self.expect(status, body, (200, 201), "create org")["id"]
        return "created " + self.org_slug

    def refuse_busy_org(self):
        """A leftover of a killed run holds the slot; say so, never delete what this run did not make."""
        status, listed = self.api("GET", "/api/provision/")
        self.expect(status, listed, (200,), "GET /api/provision/")
        held = [p.get("projectId") for p in listed if isinstance(p, dict) and p.get("orgId") == self.org_id]
        if self.containers:
            status, boxes = self.api("GET", "/api/projects")
            self.expect(status, boxes, (200,), "GET /api/projects")
            held += [p.get("id") for p in boxes if isinstance(p, dict) and p.get("orgId") == self.org_id]
        if held:
            raise SmokeError(f"org '{self.org_slug}' already holds {', '.join(map(str, held))} (an earlier run?); delete it by hand, this run will not")

    def create_project(self):
        if self.containers:
            status, body = self.api("POST", "/api/projects", {"orgId": self.org_id, "name": self.run_id})
            self.container_id = self.expect(status, body, (200, 201), "create project")["id"]
            self.created[self.container_id] = "container"
            status, body = self.api("POST", f"/api/projects/{self.container_id}/databases", {"databaseType": "POSTGRESQL"}, prefer="respond-async")
        else:
            status, body = self.api("POST", "/api/provision/", {"projectName": self.run_id, "orgId": self.org_id, "databaseType": "POSTGRESQL"}, prefer="respond-async")
        self.database_id = self.expect(status, body, (200, 201, 202), "create database").get("projectId") or ""
        if not self.database_id:
            raise SmokeError("create database answered without a project id")
        self.created[self.database_id] = "database"

    def wait_ready(self):
        def probe():
            status, body = self.api("GET", f"/api/provision/{self.database_id}/")
            if status != 200:
                raise SmokeError(f"status check answered {status}")
            if body.get("status") == "FAILED":
                raise SmokeError("database failed: " + describe(body))
            return body if body.get("status") == "ACTIVE" else None
        self.poll(self.ready_timeout, probe)

    def query_engine(self):
        marker = "hello-" + self.run_id
        sql = f"CREATE TABLE notes (id serial primary key, body text not null); INSERT INTO notes (body) VALUES ('{marker}');"
        status, body = self.api("POST", f"/api/schema/{self.database_id}/query", {"query": sql})
        self.expect(status, body, (200,), "create table")
        status, key = self.api("POST", f"/api/projects/{self.database_id}/sdk-keys/", {"name": "smoke", "keyType": "secret"})
        plaintext = self.secret(str(self.expect(status, key, (200, 201), "create key").get("plaintext") or ""))
        auth = f"{self.api_url}/auth/{self.org_slug}/{self.database_id}"
        status, tok = self.http.call("POST", auth + "/token", {"grant_type": "api_key", "api_key": plaintext})
        access = self.secret(str(self.expect(status, tok, (200,), "key exchange").get("accessToken") or ""))
        query = {"query": "{ publicNotes { id body } }"}
        graphql_url = f"{self.api_url}/{self.database_id}/graphql"
        self.poll(120, lambda: True if marker in json.dumps(self.http.call("POST", graphql_url, query, access)[1]) else None)
        status, rest = self.http.call("GET", f"{self.api_url}/{self.database_id}/api/v1/notes", token=access)
        if status != 200 or marker not in json.dumps(rest):
            raise SmokeError(f"REST read answered {status} without the row")
        status, anon = self.http.call("POST", graphql_url, query)
        if marker in json.dumps(anon):
            raise SmokeError("a request with no token read the row")

    # --- cleanup --------------------------------------------------------------------------
    def lookup(self, ident):
        """The org id of something this run made, or None once it is gone."""
        if self.created[ident] == "database":
            status, body = self.api("GET", f"/api/provision/{ident}/")
            if status == 404 or (status == 200 and body.get("status") == "DELETED"):
                return None
            if status != 200:
                raise SmokeError(f"status check of {ident} answered {status}")
            return body.get("orgId")
        status, boxes = self.api("GET", "/api/projects")
        self.expect(status, boxes, (200,), "GET /api/projects")
        return next((box.get("orgId") for box in boxes if box.get("id") == ident), None)

    def delete_owned(self, ident, path):
        """The one place anything is deleted: only what this run created, and only while it is in its own org."""
        if ident not in self.created:
            raise Refused(f"{ident} was not created by this run")
        org = self.lookup(ident)
        if org is None:
            return
        if org != self.org_id:
            raise Refused(f"{ident} is not in org '{self.org_slug}'")
        status, body = self.api("DELETE", path, prefer="respond-async")
        self.expect(status, body, (200, 202, 204), f"delete {ident}")
        self.poll(self.delete_timeout, lambda: True if self.lookup(ident) is None else None)

    def adopt_by_name(self):
        """A create that timed out may still have made the project: find it by this run's unique name."""
        if self.database_id or not self.org_id:
            return
        status, listed = self.api("GET", "/api/provision/")
        for item in listed if status == 200 and isinstance(listed, list) else []:
            if item.get("orgId") == self.org_id and item.get("projectName") == self.run_id:
                self.database_id = item["projectId"]
                self.created[self.database_id] = "database"

    def clean_up(self):
        left = []
        try:
            self.adopt_by_name()
        except SmokeError as err:
            left.append(f"lookup: {err}")
        if self.database_id:
            self.try_delete(left, self.database_id, f"/api/provision/{self.database_id}/")
        if self.container_id and not left:
            self.try_delete(left, self.container_id, f"/api/projects/{self.container_id}?keep_backups=false")
        elif self.container_id:
            left.append(self.container_id)
        return left

    def try_delete(self, left, ident, path):
        try:
            self.step(f"delete {ident}", lambda: self.delete_owned(ident, path))
        except SmokeError as err:
            left.append(f"{ident} ({err})")

    # --- run ------------------------------------------------------------------------------
    def run(self):
        started, failure = self.clock(), None
        # A kill or Ctrl-C must still reach the cleanup, so it becomes an ordinary failure; once the
        # cleanup starts, further signals are ignored so it cannot be cut short.
        def interrupted(*_):
            raise SmokeError("interrupted")
        for sig in (signal.SIGTERM, signal.SIGINT):
            signal.signal(sig, interrupted)
        try:
            self.out(f"base {self.base}, run {self.run_id}")
            self.out("INFO " + self.step("read config", self.read_config))
            self.step("sign in", self.sign_in)
            self.out("INFO " + self.step("own org", self.own_org))
            self.step("org has no leftovers", self.refuse_busy_org)
            self.step("create project and database", self.create_project)
            self.step("database ACTIVE", self.wait_ready)
            self.step("GraphQL, REST and anonymous refusal through the engine", self.query_engine)
        except SmokeError as err:
            failure = str(err)
        for sig in (signal.SIGTERM, signal.SIGINT):
            signal.signal(sig, signal.SIG_IGN)
        left = self.clean_up() if self.token else []
        if left:
            failure = (failure + "; " if failure else "") + "NOT CLEANED UP: " + ", ".join(left)
        if failure:
            print("FAIL " + self.http.scrub(failure), file=sys.stderr)
            return 1
        self.out(f"OK smoke passed in {self.clock() - started:.0f}s")
        return 0


def settings(env):
    base = env.get("SMOKE_BASE_URL", "https://app.excalibase.io").rstrip("/")
    host = urllib.parse.urlsplit(base).hostname or ""
    if not base.startswith("https://") and not (base.startswith("http://") and host in [h.strip("[]") for h in LOCAL_HOSTS]):
        raise SmokeError("SMOKE_BASE_URL must be https (http only for localhost)")
    password = env.get("SMOKE_PASSWORD", "")
    if env.get("SMOKE_PASSWORD_FILE"):
        try:
            with open(env["SMOKE_PASSWORD_FILE"], encoding="utf-8") as handle:
                password = handle.read().strip()
        except OSError as err:
            raise SmokeError(f"cannot read SMOKE_PASSWORD_FILE: {err.strerror}") from err
    if not password:
        raise SmokeError("set SMOKE_PASSWORD_FILE (or SMOKE_PASSWORD)")
    return {
        "base": base, "username": env.get("SMOKE_USERNAME", "admin"), "password": password,
        "org_slug": env.get("SMOKE_ORG_SLUG", "smoke"), "org_name": env.get("SMOKE_ORG_NAME", "Smoke tests (automated)"),
        "api_url": env.get("SMOKE_API_URL", ""), "ready_timeout": int(env.get("SMOKE_READY_TIMEOUT", "900")),
        "delete_timeout": int(env.get("SMOKE_DELETE_TIMEOUT", "600")),
    }


def main(env=None):
    try:
        smoke = Smoke(**settings(os.environ if env is None else env))
    except SmokeError as err:
        print("FAIL settings: " + str(err), file=sys.stderr)
        return 2
    return smoke.run()


if __name__ == "__main__":
    sys.exit(main())
