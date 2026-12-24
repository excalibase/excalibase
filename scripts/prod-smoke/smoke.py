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

The run deletes what it made at once (deleteNow with the id typed), so nothing waits out the 7-day
grace period and holds the org's project limit. A row an earlier delete left in that period counts as
gone. With project containers on, it also removes empty containers named like its own (smoke-<8 hex>)
in its own org, and nothing else.
"""
import http.client
import json
import os
import re
import secrets
import signal
import sys
import time
from datetime import datetime, timedelta, timezone
import urllib.error
import urllib.parse
import urllib.request

LOCAL_HOSTS = ("127.0.0.1", "localhost", "[::1]")
CONTAINERS_FEATURE = "projectcontainers"
JSON = "application/json"
# A database that was deleted stays in its 7-day grace period (PENDING_DELETION, stopped, its disk kept):
# for this script that is gone. Its own deletes ask not to wait. DELETING is a teardown still running.
GONE_STATUSES = ("DELETED", "PENDING_DELETION", "BACKUPS_PENDING_DELETE")
# BACKUPS_PENDING_DELETE is what a failed backup purge leaves: the backups are still stored, so a cleanup
# that finds it has not finished. It does not hold the org's slot, so for "holds" it still counts as gone.
LEFT_OVER_STATUSES = ("BACKUPS_PENDING_DELETE",)
SMOKE_NAME = re.compile(r"smoke-[0-9a-f]{8}")
# A container younger than one whole run may be another run's, still adding its database.
SWEEP_MIN_AGE = timedelta(hours=1)


def parse_time(text):
    """An RFC 3339 time as the API writes it (Go may add nanoseconds); None when it does not read."""
    match = re.fullmatch(r"(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(\.\d+)?(Z|[+-]\d\d:\d\d)", str(text or ""))
    if not match:
        return None
    zone = "+00:00" if match.group(3) == "Z" else match.group(3)
    return datetime.fromisoformat(match.group(1) + zone)
DELETE_BODY = {"confirmDeleteBackups": True}


def at_once(ident, body=None):
    """A delete that does not wait out the grace period, which would hold the org's project limit: the id typed."""
    return dict(body or {}, deleteNow=True, confirm=ident)
MAX_FAILURE = 300


class NoRedirects(urllib.request.HTTPRedirectHandler):
    """A redirect is an answer, never followed: the session token must not travel to another address."""

    def redirect_request(self, *_args, **_kwargs):
        return None


OPENER = urllib.request.build_opener(NoRedirects)


def require_https(url, what):
    parts = urllib.parse.urlsplit(url)
    local = parts.scheme == "http" and (parts.hostname or "") in [h.strip("[]") for h in LOCAL_HOSTS]
    if parts.scheme != "https" and not local:
        raise SmokeError(f"{what} must be https (http only for localhost)")
    if not parts.hostname:
        raise SmokeError(f"{what} has no host")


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

    def call(self, method, url, body=None, token=None, prefer=None, headers=None):
        headers = {"Accept": JSON, **(headers or {})}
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
                with OPENER.open(urllib.request.Request(url, data=data, method=method, headers=headers), timeout=60) as res:
                    return res.status, self.parse(res.read())
            except urllib.error.HTTPError as err:
                return err.code, self.parse(err.read())
            except (urllib.error.URLError, OSError, http.client.HTTPException) as err:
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
                 delete_timeout=600, sleep=time.sleep, clock=time.monotonic, out=print,
                 wall=lambda: datetime.now(timezone.utc)):
        self.base = base.rstrip("/")
        self.username, self.password = username, password
        self.org_slug, self.org_name = org_slug, org_name
        self.api_url = api_url.rstrip("/")
        self.ready_timeout, self.delete_timeout = ready_timeout, delete_timeout
        self.sleep, self.clock, self.out, self.wall = sleep, clock, out, wall
        self.hidden = [password]
        self.http = Http(self.hidden, sleep)
        self.run_id = "smoke-" + secrets.token_hex(4)
        self.token = self.user_id = self.org_id = ""
        self.containers = False
        self.armed = False
        self.container_id = self.database_id = ""
        self.created = {}  # id -> kind, everything this run made in its own org

    # --- plumbing -------------------------------------------------------------------------
    def secret(self, value):
        self.hidden.append(value)
        return value

    def api(self, method, path, body=None, prefer=None, token=None, headers=None):
        return self.http.call(method, self.base + path, body, self.token if token is None else token, prefer, headers)

    def step(self, name, action):
        started = self.clock()
        try:
            result = action()
        except Exception as err:
            self.out(f"FAIL {name} ({self.clock() - started:.1f}s)")
            raise SmokeError(f"{name}: {self.explain(err)}") from err
        self.out(f"PASS {name} ({self.clock() - started:.1f}s)")
        return result

    def explain(self, err):
        """One scrubbed line for any failure; an unexpected one names its type, never a traceback."""
        text = str(err) if isinstance(err, SmokeError) else f"unexpected {type(err).__name__}: {err}"
        return " ".join(self.http.scrub(text).split())[:MAX_FAILURE]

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
        status, body = self.api("GET", "/api/config")
        self.expect(status, body, (200,), "GET /api/config")
        self.containers = bool((body.get("features") or {}).get(CONTAINERS_FEATURE))
        self.api_url = self.api_url or str(body.get("apiUrl") or "").rstrip("/")
        if not self.api_url:
            raise SmokeError("no engine address: /api/config has no apiUrl and SMOKE_API_URL is not set")
        self.check_engine_url()
        return "containers " + ("on" if self.containers else "off")

    def check_engine_url(self):
        require_https(self.api_url, "the engine address (apiUrl / SMOKE_API_URL)")

    def sign_in(self):
        status, body = self.api("POST", "/api/auth/login", {"username": self.username, "password": self.password},
                                token="", headers={"X-Return-Session-Token": "true"})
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
        # With containers on, the row of a project that has no database is judged with its container below.
        held = [p.get("projectId") for p in listed if self.holds(p) and not (self.containers and p.get("noDatabase"))]
        if self.containers:
            held += [box.get("id") for box in self.list_boxes() if self.box_holds(box)]
        if held:
            raise SmokeError(f"org '{self.org_slug}' already holds {', '.join(map(str, held))} (an earlier run?); delete it by hand, this run will not")

    def holds(self, row):
        """Something in this org that is not gone: a row in its deletion grace period holds nothing."""
        return isinstance(row, dict) and row.get("orgId") == self.org_id and row.get("status") not in GONE_STATUSES

    def list_boxes(self):
        status, boxes = self.api("GET", "/api/projects")
        self.expect(status, boxes, (200,), "GET /api/projects")
        return [box for box in boxes if isinstance(box, dict) and box.get("orgId") == self.org_id]

    @staticmethod
    def held_services(box):
        """What a container holds. The row that stands for "no database yet" is not something it holds."""
        return [svc for svc in box.get("services") or [] if not svc.get("noDatabase")]

    def live_services(self, box):
        """A native container's own status never follows its databases, so what it holds is read from its services."""
        return [svc for svc in self.held_services(box) if svc.get("status") not in GONE_STATUSES]

    def box_holds(self, box):
        """In use, or not ours to remove: a container of this run's naming with nothing live in it holds nothing."""
        if box.get("status") in GONE_STATUSES:
            return False
        if self.live_services(box):
            return True
        if not SMOKE_NAME.fullmatch(str(box.get("name"))):
            return True
        # Only gone services: a finished run's. None at all: maybe a run still adding its database, unless old.
        return not self.held_services(box) and not self.sweepable(box)

    def sweepable(self, box):
        """This script's naming and old enough that no run still running can own it; an undated one is never swept."""
        created = parse_time(box.get("createdAt"))
        return bool(SMOKE_NAME.fullmatch(str(box.get("name")))) and created is not None and self.wall() - created >= SWEEP_MIN_AGE

    def sweep_empty_containers(self):
        """Remove the containers earlier runs left empty: this org, this script's own name, no service at all."""
        swept = []
        for box in self.list_boxes():
            if self.sweepable(box) and not self.held_services(box) and box.get("status") not in GONE_STATUSES:
                self.created[box["id"]] = "container"
                self.delete_owned(box["id"], f"/api/projects/{box['id']}?keep_backups=false", at_once(box["id"]))
                swept.append(box["id"])
        return "removed " + (", ".join(swept) if swept else "none")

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
            if status == 404 or (status == 200 and body.get("status") in GONE_STATUSES and body.get("status") not in LEFT_OVER_STATUSES):
                return None
            if status != 200:
                raise SmokeError(f"status check of {ident} answered {status}")
            return body.get("orgId")
        status, boxes = self.api("GET", "/api/projects")
        self.expect(status, boxes, (200,), "GET /api/projects")
        return next((box.get("orgId") for box in boxes if box.get("id") == ident and box.get("status") not in GONE_STATUSES), None)

    def box_of(self, ident):
        status, boxes = self.api("GET", "/api/projects")
        self.expect(status, boxes, (200,), "GET /api/projects")
        return next((box for box in boxes if box.get("id") == ident), None)

    def delete_owned(self, ident, path, body=None):
        """The one place anything is deleted: only what this run created, and only while it is in its own org."""
        if ident not in self.created:
            raise Refused(f"{ident} was not created by this run")
        org = self.lookup(ident)
        if org is None:
            return
        if org != self.org_id:
            raise Refused(f"{ident} is not in org '{self.org_slug}'")
        status, body = self.api("DELETE", path, body, prefer="respond-async")
        self.expect(status, body, (200, 202, 204), f"delete {ident}")
        self.poll(self.delete_timeout, lambda: True if self.lookup(ident) is None else None)

    def adopt_by_name(self):
        """A create that timed out may still have made the project: find it by this run's unique name."""
        if self.database_id or not self.org_id:
            return
        status, listed = self.api("GET", "/api/provision/")
        for item in listed if status == 200 and isinstance(listed, list) else []:
            if item.get("orgId") == self.org_id and item.get("projectName") == self.run_id and not item.get("noDatabase"):
                self.database_id = item["projectId"]
                self.created[self.database_id] = "database"

    def clean_up(self):
        left = []
        try:
            self.adopt_by_name()
        except Exception as err:  # noqa: BLE001 - whatever failed, the cleanup still runs
            left.append(f"lookup: {self.explain(err)}")
        if self.database_id:
            self.try_delete(left, self.database_id, f"/api/provision/{self.database_id}/", at_once(self.database_id, DELETE_BODY))
        if self.container_id and not left:
            self.clean_up_container(left)
        elif self.container_id:
            left.append(self.container_id)
        return left

    def clean_up_container(self, left):
        """The container goes only while it is empty. One that still has a database row in a grace period (an
        earlier delete that waited) is refused by the server, so it is left for the next run's sweep."""
        try:
            box = self.box_of(self.container_id)
            if box is None:
                return
            if self.live_services(box):
                left.append(f"{self.container_id} (still holds a live service)")
            elif self.held_services(box):
                self.out(f"INFO container {self.container_id} stays until its database leaves its grace period (expected); the next run removes it")
            else:
                self.try_delete(left, self.container_id, f"/api/projects/{self.container_id}?keep_backups=false",
                                at_once(self.container_id))
        except Exception as err:  # noqa: BLE001 - whatever failed, the cleanup still runs
            left.append(f"{self.container_id} ({self.explain(err)})")

    def try_delete(self, left, ident, path, body=None):
        try:
            self.step(f"delete {ident}", lambda: self.delete_owned(ident, path, body))
        except Exception as err:  # noqa: BLE001 - whatever failed, the cleanup still runs
            left.append(f"{ident} ({self.explain(err)})")

    # --- run ------------------------------------------------------------------------------
    def on_signal(self, *_):
        """Interrupts the run once, and only while the steps are running: it disarms itself before it raises,
        so no later signal can break out of the cleanup."""
        if self.armed:
            self.armed = False
            raise SmokeError("interrupted")

    def run_steps(self):
        self.out(f"base {self.base}, run {self.run_id}")
        self.step("sign in", self.sign_in)
        self.out("INFO " + self.step("read config", self.read_config))
        self.out("INFO " + self.step("own org", self.own_org))
        self.step("org has no leftovers", self.refuse_busy_org)
        if self.containers:
            self.out("INFO " + self.step("sweep empty smoke containers", self.sweep_empty_containers))
        self.step("create project and database", self.create_project)
        self.step("database ACTIVE", self.wait_ready)
        self.step("GraphQL, REST and anonymous refusal through the engine", self.query_engine)

    def run(self):
        started, failure = self.clock(), None
        self.armed = False
        # A kill or Ctrl-C during the steps becomes an ordinary failure so the cleanup still runs.
        previous = {sig: signal.signal(sig, self.on_signal) for sig in (signal.SIGTERM, signal.SIGINT)}
        try:
            try:
                self.armed = True
                self.run_steps()
            finally:
                self.armed = False
        except Exception as err:  # noqa: BLE001 - whatever failed, the cleanup still runs
            failure = self.explain(err)
        try:
            left = self.clean_up() if self.token else []
        except Exception as err:  # noqa: BLE001 - whatever failed, the cleanup still runs
            left = [f"cleanup ({self.explain(err)})"]
        finally:
            for sig, handler in previous.items():
                signal.signal(sig, handler)
        if left:
            failure = (failure + "; " if failure else "") + "NOT CLEANED UP: " + ", ".join(left)
        if failure:
            print("FAIL " + self.http.scrub(failure), file=sys.stderr)
            return 1
        self.out(f"OK smoke passed in {self.clock() - started:.0f}s")
        return 0


def settings(env):
    base = env.get("SMOKE_BASE_URL", "https://app.excalibase.io").rstrip("/")
    require_https(base, "SMOKE_BASE_URL")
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
